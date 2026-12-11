package deck

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/k1LoW/errors"
	"google.golang.org/api/slides/v1"
)

const (
	styleBlockQuote                          = "blockquote"
	descriptionImageFromMarkdown             = "Image generated from markdown"
	descriptionTextboxFromMarkdown           = "Textbox generated from markdown"
	descriptionBlockquoteTextboxFromMarkdown = "Blockquote textbox generated from markdown"
)

// Apply the markdown slides to the presentation.
func (d *Deck) Apply(ctx context.Context, slides Slides) (err error) {
	defer func() {
		err = errors.WithStack(err)
	}()
	pages := make([]int, 0, len(slides))
	for i := range len(slides) {
		pages = append(pages, i+1)
	}
	return d.ApplyPages(ctx, slides, pages)
}

// ApplyPages applies the markdown slides to the presentation with the specified pages.
func (d *Deck) ApplyPages(ctx context.Context, ss Slides, pages []int) (err error) {
	defer func() {
		err = errors.WithStack(err)
	}()
	if slices.ContainsFunc(pages, func(page int) bool {
		return page < 1 || page > len(ss)
	}) {
		return fmt.Errorf("invalid page number in pages: %v", pages)
	}

	// Each apply starts with fresh slides and styles, including in watch mode.
	d.fresh = false
	if err := d.refresh(ctx); err != nil {
		return fmt.Errorf("failed to refresh presentation: %w", err)
	}
	if err := d.snapshotStyles(); err != nil {
		return fmt.Errorf("failed to snapshot presentation styles: %w", err)
	}
	d.stylesFrozen = true
	defer func() {
		d.stylesFrozen = false
	}()

	// Validate layouts before processing
	if err := d.validateLayouts(ss); err != nil {
		return fmt.Errorf("layout validation failed: %w", err)
	}

	layoutObjectIdMap := map[string]*slides.Page{}
	for _, l := range d.presentation.Layouts {
		layoutObjectIdMap[l.ObjectId] = l
	}
	beforeLen := len(d.presentation.Slides)

	d.logger.Debug("starting to apply pages",
		slog.Int("before_len", beforeLen), slog.Int("after_len", len(ss)), slog.Any("pages", pages))

	before := make(Slides, beforeLen)
	after := make(Slides, beforeLen)
	for i, p := range d.presentation.Slides {
		slide := convertToSlide(p, layoutObjectIdMap)
		before[i] = slide
		after[i] = slide
	}

	for _, page := range pages {
		i := page - 1
		slide := ss[i]
		if slide.Layout == "" {
			if i == 0 {
				slide.Layout = d.defaultTitleLayout
			} else {
				slide.Layout = d.defaultLayout
			}
		}
		if i < len(after) {
			after[i] = slide
		} else {
			after = append(after, slide)
		}
	}
	if len(after) > len(ss) {
		after = after[:len(ss)]
	}

	actions, err := generateActionsWithTableStyles(before, after, func(index int, tables []*Table) []*tableRender {
		if !slices.Contains(pages, index+1) {
			return nil
		}
		return d.renderTables(tables)
	})
	if err != nil {
		return fmt.Errorf("failed to generate actions: %w", err)
	}

	// Pre-fetch current images in parallel for only the slides that will be updated
	currentImages, err := d.preloadCurrentImages(ctx, actions)
	if err != nil {
		return fmt.Errorf("failed to preload current images: %w", err)
	}

	// Start uploading new images in parallel (don't wait for completion)
	uploadedCh := d.startUploadingImages(ctx, actions, currentImages)
	defer func() {
		// Clean up uploaded images in parallel
		if cleanupErr := d.cleanupUploadedImages(ctx, uploadedCh); cleanupErr != nil {
			if err == nil {
				err = fmt.Errorf("failed to cleanup uploaded images: %w", cleanupErr)
			} else {
				d.logger.Error("failed to cleanup uploaded images", slog.Any("error", cleanupErr))
			}
		}
	}()

	d.logger.Info("applying actions", slog.Any("actions", toActionLogs(actions)))

	var layoutsForAppendPages []string
	for _, action := range actions {
		if action.actionType == actionTypeAppend {
			layoutsForAppendPages = append(layoutsForAppendPages, action.slide.Layout)
		}
	}

	currentSlidesLen := len(d.presentation.Slides)
	if len(layoutsForAppendPages) > 0 {
		layoutMap := d.layoutMap()
		var layoutObjectIDs = make([]string, len(layoutsForAppendPages))
		for i, l := range layoutsForAppendPages {
			layout, ok := layoutMap[l]
			if !ok {
				return fmt.Errorf("layout not found: %q", l)
			}
			layoutObjectIDs[i] = layout.ObjectId
		}
		// prepare pages for appending new slides in advance
		if err := d.preparePages(ctx, currentSlidesLen, layoutObjectIDs); err != nil {
			return fmt.Errorf("failed to create pages: %w", err)
		}
	}

	// add sentinel action to flush remaining requests
	actions = append(actions, &action{actionType: actionTypeSentinel})
	var (
		nextAppendingIndex = currentSlidesLen
		deletingIndices    []int
		applyRequests      []*slides.Request
		appendingCount     = 0
		applyingCount      = 0
	)
	for _, action := range actions {
		if action.actionType != actionTypeAppend && action.actionType != actionTypeUpdate &&
			len(applyRequests) > 0 {

			if err := d.batchUpdate(ctx, applyRequests); err != nil {
				return fmt.Errorf("failed to apply pages in batches: %w", err)
			}

			// Fill table content for updated/appended slides
			if err := d.fillTableContentForActions(ctx, actions); err != nil {
				return err
			}
			if appendingCount > 0 {
				d.logger.Info("appended pages", slog.Int("count", appendingCount))
				appendingCount = 0
			}
			if applyingCount > 0 {
				d.logger.Info("applied pages", slog.Int("count", applyingCount))
				applyingCount = 0
			}
			applyRequests = nil
		}
		if action.actionType != actionTypeDelete && len(deletingIndices) > 0 {
			// The indexes of consecutive delete actions are sorted in descending order,
			// so no position adjustment is necessary.
			if err := d.DeletePages(ctx, deletingIndices); err != nil {
				return fmt.Errorf("failed to delete pages: %w", err)
			}
			deletingIndices = nil
		}
		switch action.actionType {
		case actionTypeAppend:
			d.logger.Info("preparing to append new page")
			if reqs, err := d.prepareToApplyPage(ctx, nextAppendingIndex, action.slide, nil); err != nil {
				return fmt.Errorf("failed to apply page: %w", err)
			} else if len(reqs) > 0 {
				applyRequests = append(applyRequests, reqs...)
			}
			appendingCount++
			nextAppendingIndex++
		case actionTypeUpdate:
			d.logger.Info("preparing to apply page", slog.Int("index", action.index))
			if reqs, err := d.prepareToApplyPage(ctx, action.index, action.slide, currentImages[action.index]); err != nil {
				return fmt.Errorf("failed to apply page: %w", err)
			} else if len(reqs) > 0 {
				applyRequests = append(applyRequests, reqs...)
			}
			applyingCount++
		case actionTypeMove:
			if err := d.MovePage(ctx, action.index, action.moveToIndex); err != nil {
				return fmt.Errorf("failed to move page: %w", err)
			}
		case actionTypeDelete:
			deletingIndices = append(deletingIndices, action.index)
		}
	}
	return d.refresh(ctx)
}

type actionLog struct {
	ActionType  actionType `json:"action_type"`
	Titles      []string   `json:"titles,omitempty"`
	Index       *int       `json:"index,omitempty"`
	MoveToIndex *int       `json:"move_to_index,omitempty"`
}

func toActionLogs(actions []*action) []*actionLog {
	var actionLogs = make([]*actionLog, len(actions))
	for i, action := range actions {
		actionLogs[i] = &actionLog{
			ActionType:  action.actionType,
			Titles:      action.slide.Titles,
			Index:       &action.index,
			MoveToIndex: &action.moveToIndex,
		}
	}
	return actionLogs
}

var apiErrReg = regexp.MustCompile(`googleapi: Error 400: Invalid requests\[([0-9]+)\]\.`)

func (d *Deck) batchUpdate(ctx context.Context, requests []*slides.Request) error {
	d.logger.Info("batch updating presentation request", slog.Int("count", len(requests)))
	d.fresh = false
	// Although there is no explicit request limit specified in the Google Slides API specifications,
	// we will set an upper limit as a precaution.
	// After testing several times, it handles around 1,000 requests without any issues so that we will
	// set the upper limit at that point for now.
	// This limit corresponds to approximately 100 pages of presentation requests.
	const reqCountLimit = 1000
	reqLen := len(requests)
	var groups [][]*slides.Request
	for i := 0; i < reqLen; i += reqCountLimit {
		end := min(i+reqCountLimit, reqLen)
		groups = append(groups, requests[i:end])
	}
	for _, requests := range groups {
		req := &slides.BatchUpdatePresentationRequest{
			Requests: requests,
		}
		if _, err := d.srv.Presentations.BatchUpdate(d.id, req).Context(ctx).Do(); err != nil {
			errMsg := err.Error()
			if matches := apiErrReg.FindStringSubmatch(errMsg); len(matches) == 2 {
				errIndex, err := strconv.Atoi(matches[1])
				if err == nil && errIndex < len(requests) {
					errReq := requests[errIndex]
					d.logger.Debug("invalid request found in batchUpdate", slog.Any("request", errReq), slog.Int("index", errIndex))
				}
			}
			return fmt.Errorf("failed to batch update presentation: %w", err)
		}
	}
	return nil
}

// planOutsideImages reports which desired images are already on the slide outside the image placeholders,
// and which current images from Markdown are stale and must be deleted. placed holds the images now in the
// placeholders and current the images outside them.
// The desired images are paired with all current images the way Slide.Equal pairs them, so an image outside the
// placeholders is not kept for a desired image that a placeholder already holds, nor for a similar image when a
// closer one is wanted in a placeholder.
// The order outside the placeholders does not matter, because Slide.Equal ignores it there. Recreating an image only
// to reorder it would drop the position and size set by hand.
// A current image pairs whether or not it is marked as from Markdown, because that mark is only its alt text,
// which can be replaced in Google Slides, and images built with NewImage never get it.
// Images in placeholders are never kept, because each placeholder is refilled with the image at its position.
func planOutsideImages(desired []*Image, placeholderCount int, placed, current []*Image) (keep []bool, stale []*Image) {
	keep = make([]bool, len(desired))
	kept := make([]bool, len(current))
	all := slices.Concat(placed, current)
	// The tie breaker prefers pairing a desired placeholder image with a placeholder image and a desired outside
	// image with an outside image, which are the pairings Slide.Equal checks first.
	pair, _, _ := assignImages(desired, all, func(i, j int) (bool, int) {
		if (i < placeholderCount) == (j < len(placed)) {
			return true, 0
		}
		return true, 1
	})
	for i, j := range pair {
		if i >= placeholderCount && j >= len(placed) {
			keep[i] = true
			kept[j-len(placed)] = true
		}
	}
	for i, c := range current {
		if !kept[i] && c.fromMarkdown {
			stale = append(stale, c)
		}
	}
	return keep, stale
}

func (d *Deck) prepareToApplyPage(ctx context.Context, index int, slide *Slide, preloaded *currentImageData) (
	requests []*slides.Request, err error) {

	defer func() {
		err = errors.WithStack(err)
	}()

	layoutMap := d.layoutMap()
	layout, ok := layoutMap[slide.Layout]
	if !ok {
		return nil, fmt.Errorf("layout not found: %q", slide.Layout)
	}

	if len(d.presentation.Slides) <= index {
		return nil, fmt.Errorf("index out of range: %d", index)
	}
	if slide.Freeze {
		d.logger.Info("skip applying page. because freeze:true", slog.Int("index", index))
		return nil, nil
	}
	currentSlide := d.presentation.Slides[index]
	if currentSlide.SlideProperties.LayoutObjectId != layout.ObjectId {
		if err := d.updateLayout(ctx, index, slide); err != nil {
			return nil, err
		}
		// Reset preloaded data since layout has changed and internal page is changed.
		preloaded = nil
	}

	var (
		titles                    []placeholder
		subtitles                 []placeholder
		bodies                    []placeholder
		imagePlaceholders         []placeholder
		currentImages             []*Image
		placedImages              []*Image
		currentImageObjectIDMap   = map[*Image]string{} // key: *Image, value: objectID
		currentTextBoxes          []*textBox
		currentBlockquoteIDs      []string
		currentTextBoxObjectIDMap = map[*textBox]string{} // key: *textBox, value: objectID
		currentTables             []*slides.PageElement
	)

	// Use preloaded image data if available, otherwise fetch on demand
	if preloaded != nil {
		currentImages = preloaded.currentImages
		currentImageObjectIDMap = preloaded.currentImageObjectIDMap
		placedImages = preloaded.placedImages
	}

	currentSlide = d.presentation.Slides[index]
	for _, element := range currentSlide.PageElements {
		switch {
		case element.Shape != nil && element.Shape.Placeholder != nil:
			switch element.Shape.Placeholder.Type {
			case "CENTERED_TITLE", "TITLE":
				titles = append(titles, placeholder{
					objectID: element.ObjectId,
					x:        element.Transform.TranslateX,
					y:        element.Transform.TranslateY,
				})
				requests = append(requests, d.clearPlaceholderRequests(element)...)
			case "SUBTITLE":
				subtitles = append(subtitles, placeholder{
					objectID: element.ObjectId,
					x:        element.Transform.TranslateX,
					y:        element.Transform.TranslateY,
				})
				requests = append(requests, d.clearPlaceholderRequests(element)...)
			case "BODY":
				bodies = append(bodies, placeholder{
					objectID: element.ObjectId,
					x:        element.Transform.TranslateX,
					y:        element.Transform.TranslateY,
				})
				requests = append(requests, d.clearPlaceholderRequests(element)...)
			}
		case element.Image != nil && element.Image.Placeholder != nil:
			imagePlaceholders = append(imagePlaceholders, placeholder{
				objectID: element.ObjectId,
				x:        element.Transform.TranslateX,
				y:        element.Transform.TranslateY,
			})
			if preloaded == nil && element.Image.ContentUrl != "" {
				image, err := NewImage(element.Image.ContentUrl)
				if err != nil {
					return nil, fmt.Errorf("failed to create image from %s: %w", element.Image.ContentUrl, err)
				}
				image.link = imageLink(element.Image)
				placedImages = append(placedImages, image)
			}
		case element.Image != nil && preloaded == nil:
			// Only fetch images on demand if preloaded data is not available
			var (
				image *Image
				err   error
			)
			if element.Description == descriptionImageFromMarkdown {
				image, err = NewImageFromMarkdown(element.Image.ContentUrl)
				if err != nil {
					return nil, fmt.Errorf("failed to create image from code block %s: %w", element.Image.ContentUrl, err)
				}
			} else {
				image, err = NewImage(element.Image.ContentUrl)
				if err != nil {
					return nil, fmt.Errorf("failed to create image from %s: %w", element.Image.ContentUrl, err)
				}
			}
			image.link = imageLink(element.Image)
			currentImages = append(currentImages, image)
			currentImageObjectIDMap[image] = element.ObjectId
		case element.Shape != nil && element.Shape.ShapeType == "TEXT_BOX" && element.Shape.Text != nil:
			tb := &textBox{}
			tb.fromMarkdown = element.Description == descriptionTextboxFromMarkdown ||
				element.Description == descriptionBlockquoteTextboxFromMarkdown
			if element.Description == descriptionBlockquoteTextboxFromMarkdown {
				currentBlockquoteIDs = append(currentBlockquoteIDs, element.ObjectId)
			}
			tb.paragraphs = convertToParagraphs(element.Shape.Text)
			currentTextBoxes = append(currentTextBoxes, tb)
			currentTextBoxObjectIDMap[tb] = element.ObjectId
		case element.Table != nil:
			currentTables = append(currentTables, element)
		}
	}
	var speakerNotesID string
	for _, element := range currentSlide.SlideProperties.NotesPage.PageElements {
		if element.Shape != nil && element.Shape.Placeholder != nil {
			if element.Shape.Placeholder.Type == "BODY" {
				speakerNotesID = element.ObjectId
				requests = append(requests, d.clearPlaceholderRequests(element)...)
			}
		}
	}
	if speakerNotesID == "" {
		return nil, fmt.Errorf("speaker notes not found")
	}

	// set titles
	sortPlaceholders(titles)
	for i, b := range slide.TitleBodies {
		if len(titles) <= i {
			break
		}
		reqs, styleReqs, err := d.applyParagraphsRequests(titles[i].objectID, b.Paragraphs)
		if err != nil {
			return nil, fmt.Errorf("failed to apply paragraphs for title: %w", err)
		}
		requests = append(requests, reqs...)
		requests = append(requests, styleReqs...)
	}

	// set subtitles
	sortPlaceholders(subtitles)
	for i, b := range slide.SubtitleBodies {
		if len(subtitles) <= i {
			break
		}
		reqs, styleReqs, err := d.applyParagraphsRequests(subtitles[i].objectID, b.Paragraphs)
		if err != nil {
			return nil, fmt.Errorf("failed to apply paragraphs for subtitle: %w", err)
		}
		requests = append(requests, reqs...)
		requests = append(requests, styleReqs...)
	}

	// set speaker notes
	requests = append(requests, &slides.Request{
		InsertText: &slides.InsertTextRequest{
			ObjectId: speakerNotesID,
			Text:     slide.SpeakerNote,
		},
	})

	// set bodies
	sortPlaceholders(bodies)
	for i, body := range slide.Bodies {
		if len(bodies) <= i {
			continue
		}
		reqs, styleReqs, err := d.applyParagraphsRequests(bodies[i].objectID, body.Paragraphs)
		if err != nil {
			return nil, fmt.Errorf("failed to apply paragraphs: %w", err)
		}
		requests = append(requests, reqs...)
		requests = append(requests, styleReqs...)
	}

	// set images
	sortPlaceholders(imagePlaceholders)
	keepImages, staleImages := planOutsideImages(slide.Images, len(imagePlaceholders), placedImages, currentImages)
	for i, image := range slide.Images {
		if keepImages[i] {
			continue
		}

		// Wait for image upload to complete
		info, err := image.UploadInfo(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to upload image: %w", err)
		}
		if info == nil {
			return nil, fmt.Errorf("image not uploaded or webContentLink is empty")
		}
		var imageObjectID string
		if len(imagePlaceholders) > i {
			imageReplaceMethod := "CENTER_CROP"
			if info.codeBlock {
				// In the case of code blocks, it is important that the entire image can be seen
				// without being cropped, so switch the replace method.
				imageReplaceMethod = "CENTER_INSIDE"
			}
			imageObjectID = imagePlaceholders[i].objectID
			requests = append(requests, &slides.Request{
				ReplaceImage: &slides.ReplaceImageRequest{
					ImageObjectId:      imageObjectID,
					ImageReplaceMethod: imageReplaceMethod,
					Url:                info.url,
				},
			})
		} else {
			imageObjectID = fmt.Sprintf("image-%s", uuid.New().String())
			imageReq := &slides.CreateImageRequest{
				ObjectId: imageObjectID,
				ElementProperties: &slides.PageElementProperties{
					PageObjectId: currentSlide.ObjectId,
					Transform: &slides.AffineTransform{
						ScaleX:     1.0,
						ScaleY:     1.0,
						TranslateX: float64(i+1) * 100000,
						TranslateY: float64(i+1) * 100000,
						Unit:       "EMU",
					},
				},
				Url: info.url,
			}
			requests = append(requests, &slides.Request{
				CreateImage: imageReq,
			})
		}
		// ReplaceImage keeps the link of the image it replaces, so a placeholder also gets its link cleared
		// when the image now placed there has none.
		if info.link != "" || len(imagePlaceholders) > i {
			var link *slides.Link
			if info.link != "" {
				link = &slides.Link{Url: info.link}
			}
			requests = append(requests, &slides.Request{
				UpdateImageProperties: &slides.UpdateImagePropertiesRequest{
					ObjectId:        imageObjectID,
					ImageProperties: &slides.ImageProperties{Link: link},
					Fields:          "link",
				},
			})
		}
		if image.fromMarkdown {
			requests = append(requests, &slides.Request{
				UpdatePageElementAltText: &slides.UpdatePageElementAltTextRequest{
					ObjectId:    imageObjectID,
					Description: descriptionImageFromMarkdown,
				},
			})
		}
	}

	// set tables - compare with existing and only create/update as needed
	if slide.renderedTables == nil {
		slide.renderedTables = d.renderTables(slide.Tables)
	}
	tableRequests, err := d.handleTableUpdates(currentSlide.ObjectId, slide.renderedTables, currentTables)
	if err != nil {
		return nil, fmt.Errorf("failed to handle table updates: %w", err)
	}
	requests = append(requests, tableRequests...)

	blockquoteReqs, reuseBlockquotes, err := d.handleBlockquotes(
		currentSlide.ObjectId, slide.BlockQuotes, currentTextBoxes, currentBlockquoteIDs)
	if err != nil {
		return nil, err
	}
	requests = append(requests, blockquoteReqs...)

	// set skip flag to slide
	requests = append(requests, &slides.Request{
		UpdateSlideProperties: &slides.UpdateSlidePropertiesRequest{
			ObjectId: currentSlide.ObjectId,
			SlideProperties: &slides.SlideProperties{
				IsSkipped: slide.Skip,
			},
			Fields: "isSkipped",
		},
	})

	// prune unmatched images via markdown
	for _, currentImage := range staleImages {
		imageObjectID, ok := currentImageObjectIDMap[currentImage]
		if !ok {
			return nil, fmt.Errorf("image object ID not found for image: %s", currentImage.url)
		}
		requests = append(requests, &slides.Request{
			DeleteObject: &slides.DeleteObjectRequest{
				ObjectId: imageObjectID,
			},
		})
	}

	// prune unmatched text boxes via markdown
	for _, currentTextBox := range currentTextBoxes {
		if !currentTextBox.fromMarkdown || slices.ContainsFunc(slide.BlockQuotes, func(bq *BlockQuote) bool {
			return slices.EqualFunc(currentTextBox.paragraphs, bq.Paragraphs, paragraphEqual)
		}) {
			continue
		}
		textBoxObjectID, ok := currentTextBoxObjectIDMap[currentTextBox]
		if !ok {
			return nil, fmt.Errorf("text box object ID not found for text box: %v", currentTextBox.paragraphs)
		}
		if reuseBlockquotes && slices.Contains(currentBlockquoteIDs, textBoxObjectID) {
			continue
		}
		requests = append(requests, &slides.Request{
			DeleteObject: &slides.DeleteObjectRequest{
				ObjectId: textBoxObjectID,
			},
		})
	}

	return requests, nil
}

func (d *Deck) applyParagraphsRequests(objectID string, paragraphs []*Paragraph) (reqs []*slides.Request, styleReqs []*slides.Request, err error) {
	defer func() {
		err = errors.WithStack(err)
	}()

	bulletRanges := map[int]*bulletRange{}
	count := int64(0)
	var textBuilder strings.Builder
	bulletStartIndex := int64(0) // reset per body
	bulletEndIndex := int64(0)   // reset per body
	currentBullet := BulletNone
	for j, paragraph := range paragraphs {
		plen := 0
		if paragraph.Bullet != BulletNone {
			if paragraph.Nesting > 0 {
				textBuilder.WriteString(strings.Repeat("\t", paragraph.Nesting))
				plen += paragraph.Nesting
			}
		}
		for _, fragment := range paragraph.Fragments {
			// In Google Slides, pressing Enter creates a paragraph break, and pressing Shift + Enter
			// creates an inline line break. The inline line break seems to be treated as a vertical
			// tab around API data, so convert it to a vertical tab.
			fValue := strings.ReplaceAll(fragment.Value, "\n", "\v")
			flen := countString(fragment.Value)

			if r := d.getInlineStyleRequest(fragment); r != nil {
				startIndex := count + int64(plen)
				styleReqs = append(styleReqs, &slides.Request{
					UpdateTextStyle: &slides.UpdateTextStyleRequest{
						ObjectId: objectID,
						Style:    r.Style,
						Fields:   r.Fields,
						TextRange: &slides.Range{
							Type:       "FIXED_RANGE",
							StartIndex: new(startIndex),
							EndIndex:   new(startIndex + int64(flen)),
						},
					},
				})
			}
			plen += flen
			textBuilder.WriteString(fValue)
		}

		if len(paragraphs) > j+1 {
			textBuilder.WriteString("\n")
			plen++
		}

		if paragraph.Bullet != BulletNone {
			if paragraph.Nesting == 0 && currentBullet != paragraph.Bullet {
				bulletStartIndex = count
				bulletEndIndex = count
				bulletRanges[int(bulletStartIndex)] = &bulletRange{
					bullet: paragraph.Bullet,
					start:  bulletStartIndex,
					end:    bulletEndIndex,
				}
			}
			bulletEndIndex += int64(plen)
			bulletRanges[int(bulletStartIndex)].end = bulletEndIndex
		}
		currentBullet = paragraph.Bullet
		count += int64(plen)
	}

	reqs = append(reqs, &slides.Request{
		InsertText: &slides.InsertTextRequest{
			ObjectId: objectID,
			Text:     textBuilder.String(),
		},
	})
	var bulletRangeSlice []*bulletRange
	for _, r := range bulletRanges {
		bulletRangeSlice = append(bulletRangeSlice, r)
	}
	// reverse sort
	// Because the Range changes each time it is converted to a list, convert from the end to a list.
	sort.Slice(bulletRangeSlice, func(i, j int) bool {
		return bulletRangeSlice[i].start > bulletRangeSlice[j].start
	})
	for _, r := range bulletRangeSlice {
		startIndex := r.start
		endIndex := r.end - 1
		if startIndex <= endIndex {
			endIndex++
		}
		styleReqs = append(styleReqs, &slides.Request{
			CreateParagraphBullets: &slides.CreateParagraphBulletsRequest{
				ObjectId:     objectID,
				BulletPreset: convertBullet(r.bullet),
				TextRange: &slides.Range{
					Type:       "FIXED_RANGE",
					StartIndex: new(startIndex),
					EndIndex:   new(endIndex),
				},
			},
		})
	}

	return reqs, styleReqs, nil
}

func (d *Deck) clearPlaceholderRequests(elm *slides.PageElement) []*slides.Request {
	if elm.Shape.Text == nil {
		return nil
	}
	return []*slides.Request{{
		UpdateTextStyle: &slides.UpdateTextStyleRequest{
			ObjectId: elm.ObjectId,
			Style: &slides.TextStyle{
				Bold:   false,
				Italic: false,
			},
			TextRange: &slides.Range{
				Type: "ALL",
			},
			Fields: "*",
		},
	}, {
		DeleteParagraphBullets: &slides.DeleteParagraphBulletsRequest{
			ObjectId: elm.ObjectId,
			TextRange: &slides.Range{
				Type: "ALL",
			},
		},
	}, {
		DeleteText: &slides.DeleteTextRequest{
			ObjectId: elm.ObjectId,
			TextRange: &slides.Range{
				Type: "ALL",
			},
		},
	}}
}

// countString counts the number of characters in a string, considering UTF-16 surrogate pairs.
// This is because Google Slides' character count is derived from JavaScript.
func countString(s string) int {
	length := 0
	for _, r := range s {
		if r <= 0xFFFF && (r < 0xD800 || r > 0xDFFF) {
			length++
		} else {
			length += 2
		}
	}
	return length
}

func convertBullet(b Bullet) string {
	switch b {
	case BulletDash:
		return "BULLET_DISC_CIRCLE_SQUARE"
	case BulletNumbered:
		return "NUMBERED_DIGIT_ALPHA_ROMAN"
	default:
		return "UNRECOGNIZED"
	}
}

// getBulletPresetFromSlidesBullet converts a slides.Bullet to a BulletPreset string.
func getBulletPresetFromSlidesBullet(bullet *slides.Bullet) Bullet {
	if bullet == nil || bullet.Glyph == "" {
		return BulletNone
	}
	glyph := bullet.Glyph
	if numberedBulletReg.MatchString(glyph) {
		return BulletNumbered
	}
	// Default to disc/circle/square bullets
	return BulletDash
}

func (d *Deck) updateLayout(ctx context.Context, index int, slide *Slide) (err error) {
	defer func() {
		err = errors.WithStack(err)
	}()
	currentSlide := d.presentation.Slides[index]
	// create new page
	if err := d.createPage(ctx, index+1, slide); err != nil {
		return err
	}

	newSlide := d.presentation.Slides[index+1]
	var (
		reqs       []*slides.Request
		insertReqs []*slides.Request
		styleReqs  []*slides.Request
		bulletReqs []*slides.Request
	)

	for _, element := range currentSlide.PageElements {
		// copy images from the current slide to the new slide
		if element.Image != nil && element.Image.ContentUrl != "" {
			var imageObjectID string
			if element.Description == descriptionImageFromMarkdown {
				imageObjectID = fmt.Sprintf("image-%s", uuid.New().String())
			}
			reqs = append(reqs, &slides.Request{
				CreateImage: &slides.CreateImageRequest{
					ObjectId: imageObjectID,
					ElementProperties: &slides.PageElementProperties{
						Size:         element.Size,
						Transform:    element.Transform,
						PageObjectId: newSlide.ObjectId,
					},
					Url: element.Image.ContentUrl,
				},
			})
			if imageObjectID != "" {
				reqs = append(reqs, &slides.Request{
					UpdatePageElementAltText: &slides.UpdatePageElementAltTextRequest{
						ObjectId:    imageObjectID,
						Description: descriptionImageFromMarkdown,
					},
				})
			}
		}
		// copy shapes from the current slide to the new slide
		if element.Shape != nil && element.Shape.Placeholder == nil && element.Description != descriptionTextboxFromMarkdown {
			type paragraphInfo struct {
				startIndex   int64
				endIndex     int64
				bullet       *slides.Bullet
				nestingLevel int64
			}

			var paragraphInfos []paragraphInfo
			currentIndex := int64(0)
			var textBuilder strings.Builder
			shapeObjectID := fmt.Sprintf("shape-%s", uuid.New().String())

			for _, textElement := range element.Shape.Text.TextElements {
				if textElement.ParagraphMarker != nil {
					pInfo := paragraphInfo{
						startIndex: currentIndex,
					}
					if textElement.ParagraphMarker.Bullet != nil {
						pInfo.bullet = textElement.ParagraphMarker.Bullet
						pInfo.nestingLevel = textElement.ParagraphMarker.Bullet.NestingLevel
					}
					paragraphInfos = append(paragraphInfos, pInfo)
				}

				if textElement.TextRun != nil {
					runText := textElement.TextRun.Content

					// Handle nesting by adding tabs
					if len(paragraphInfos) > 0 && currentIndex == paragraphInfos[len(paragraphInfos)-1].startIndex {
						// This is the start of a bulleted paragraph
						if paragraphInfos[len(paragraphInfos)-1].nestingLevel > 0 {
							// Add tabs for nesting
							tabs := strings.Repeat("\t", int(paragraphInfos[len(paragraphInfos)-1].nestingLevel))
							textBuilder.WriteString(tabs)
							currentIndex += int64(countString(tabs))
						}
					}

					textBuilder.WriteString(runText)

					// Adjust style indices based on actual position in new text
					if textElement.TextRun.Style != nil {
						startIdx := currentIndex
						endIdx := currentIndex + int64(countString(runText))
						styleReqs = append(styleReqs, &slides.Request{
							UpdateTextStyle: &slides.UpdateTextStyleRequest{
								ObjectId: shapeObjectID,
								Style:    textElement.TextRun.Style,
								TextRange: &slides.Range{
									Type:       "FIXED_RANGE",
									StartIndex: new(startIdx),
									EndIndex:   new(endIdx),
								},
								Fields: "*",
							},
						})
					}
					currentIndex += int64(countString(runText))
				}
			}

			// Update end indices for paragraphs
			for i := range paragraphInfos {
				if i < len(paragraphInfos)-1 {
					paragraphInfos[i].endIndex = paragraphInfos[i+1].startIndex - 1
				} else {
					paragraphInfos[i].endIndex = currentIndex - 1
				}
			}
			reqs = append(reqs, &slides.Request{
				CreateShape: &slides.CreateShapeRequest{
					ObjectId: shapeObjectID,
					ElementProperties: &slides.PageElementProperties{
						Size:         element.Size,
						Transform:    element.Transform,
						PageObjectId: newSlide.ObjectId,
					},
					ShapeType: element.Shape.ShapeType,
				},
			})
			styleReqs = append(styleReqs, &slides.Request{
				UpdateShapeProperties: &slides.UpdateShapePropertiesRequest{
					ObjectId:        shapeObjectID,
					ShapeProperties: element.Shape.ShapeProperties,
					Fields:          "contentAlignment,link,outline,shadow,shapeBackgroundFill",
				},
			})

			insertReqs = append(insertReqs, &slides.Request{
				InsertText: &slides.InsertTextRequest{
					ObjectId: shapeObjectID,
					Text:     strings.TrimSuffix(textBuilder.String(), "\n"),
				},
			})

			var br *bulletRange
			for _, pInfo := range paragraphInfos {
				if pInfo.bullet == nil {
					if br != nil {
						bulletReqs = append(bulletReqs, &slides.Request{
							CreateParagraphBullets: &slides.CreateParagraphBulletsRequest{
								ObjectId:     shapeObjectID,
								BulletPreset: convertBullet(br.bullet),
								TextRange: &slides.Range{
									Type:       "FIXED_RANGE",
									StartIndex: new(br.start),
									EndIndex:   new(br.end),
								},
							},
						})
						br = nil
					}
					continue
				}
				if br == nil {
					br = &bulletRange{
						bullet: getBulletPresetFromSlidesBullet(pInfo.bullet),
						start:  pInfo.startIndex,
						end:    pInfo.endIndex,
					}
				} else {
					br.end = pInfo.endIndex
				}
			}
			if br != nil {
				bulletReqs = append(bulletReqs, &slides.Request{
					CreateParagraphBullets: &slides.CreateParagraphBulletsRequest{
						ObjectId:     shapeObjectID,
						BulletPreset: convertBullet(br.bullet),
						TextRange: &slides.Range{
							Type:       "FIXED_RANGE",
							StartIndex: new(br.start),
							EndIndex:   new(br.end),
						},
					},
				})
			}

			// reverse sort
			// Because the Range changes each time it is converted to a list, convert from the end to a list.
			sort.Slice(bulletReqs, func(i, j int) bool {
				return *bulletReqs[i].CreateParagraphBullets.TextRange.StartIndex > *bulletReqs[j].CreateParagraphBullets.TextRange.StartIndex
			})

			if len(styleReqs) > 0 || len(bulletReqs) > 0 {
				// Apply styles first, then bullets (important for correct rendering)
				insertReqs = append(insertReqs, styleReqs...)
				insertReqs = append(insertReqs, bulletReqs...)
				styleReqs = nil  // reset after adding to requests
				bulletReqs = nil // reset after adding to requests
			}
		}
	}
	reqs = append(reqs, insertReqs...)
	if len(reqs) > 0 {
		if err := d.batchUpdate(ctx, reqs); err != nil {
			return fmt.Errorf("failed to copy images or insert text: %w", err)
		}
	}
	if err := d.DeletePages(ctx, []int{index}); err != nil {
		return err
	}
	return nil
}
