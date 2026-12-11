package deck

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/k1LoW/errors"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"
	"google.golang.org/api/drive/v3"
	"google.golang.org/api/slides/v1"
)

const maxPreloadWorkersNum = 4

// currentImageData holds the result of parallel image fetching.
type currentImageData struct {
	currentImages           []*Image
	currentImageObjectIDMap map[*Image]string
	// Images now in image placeholders. They are refilled rather than kept, but planOutsideImages needs them so that
	// an image outside the placeholders is not paired with a desired image the placeholder already holds.
	placedImages []*Image
}

// imageToPreload holds image information with slide context.
type imageToPreload struct {
	slideIndex     int
	imageIndex     int    // index within the slide
	existingURL    string // URL of existing image
	objectID       string // objectID of existing image
	isFromMarkdown bool   // whether this image is from markdown
	externalLink   string // external link associated with the image, if any
	inPlaceholder  bool   // whether this image is in an image placeholder
}

// imageResult holds the result of image processing.
type imageResult struct {
	slideIndex    int
	imageIndex    int
	image         *Image
	objectID      string
	inPlaceholder bool
}

// preloadCurrentImages pre-fetches current images for all slides that will be processed.
func (d *Deck) preloadCurrentImages(ctx context.Context, actions []*action) (map[int]*currentImageData, error) {
	result := make(map[int]*currentImageData)

	// Collect all images that need preloading
	var imagesToPreload []imageToPreload

	for _, action := range actions {
		switch action.actionType {
		case actionTypeUpdate:
			// Extract existing images from the current slide
			if action.index < len(d.presentation.Slides) {
				currentSlide := d.presentation.Slides[action.index]
				imageIndexInSlide := 0
				placedIndexInSlide := 0
				for _, element := range currentSlide.PageElements {
					if element.Image == nil || element.Image.ContentUrl == "" {
						continue
					}
					inPlaceholder := element.Image.Placeholder != nil
					index := imageIndexInSlide
					if inPlaceholder {
						index = placedIndexInSlide
						placedIndexInSlide++
					} else {
						imageIndexInSlide++
					}
					imagesToPreload = append(imagesToPreload, imageToPreload{
						slideIndex:     action.index,
						imageIndex:     index,
						existingURL:    element.Image.ContentUrl,
						objectID:       element.ObjectId,
						isFromMarkdown: element.Description == descriptionImageFromMarkdown,
						externalLink:   imageLink(element.Image),
						inPlaceholder:  inPlaceholder,
					})
				}
			}
		}
	}

	if len(imagesToPreload) == 0 {
		return result, nil
	}
	d.logger.Info("preloading current images", slog.Int("count", len(imagesToPreload)))

	// Process images in parallel
	sem := semaphore.NewWeighted(maxPreloadWorkersNum)
	eg, ctx := errgroup.WithContext(ctx)
	resultCh := make(chan imageResult, len(imagesToPreload))

	for _, imgToPreload := range imagesToPreload {
		eg.Go(func() error {
			// Try to acquire semaphore
			if err := sem.Acquire(ctx, 1); err != nil {
				return err
			}
			defer sem.Release(1)

			var image *Image
			var err error

			// Create Image from existing URL
			if imgToPreload.isFromMarkdown {
				image, err = NewImageFromMarkdown(imgToPreload.existingURL)
			} else {
				image, err = NewImage(imgToPreload.existingURL)
			}
			if err != nil {
				return fmt.Errorf("failed to preload image from URL %s: %w", imgToPreload.existingURL, err)
			}
			image.link = imgToPreload.externalLink

			resultCh <- imageResult{
				slideIndex:    imgToPreload.slideIndex,
				imageIndex:    imgToPreload.imageIndex,
				image:         image,
				objectID:      imgToPreload.objectID,
				inPlaceholder: imgToPreload.inPlaceholder,
			}
			return nil
		})
	}

	if err := eg.Wait(); err != nil {
		return nil, fmt.Errorf("failed to preload images: %w", err)
	}
	close(resultCh)

	// Collect results and build currentImageData directly with proper ordering
	for res := range resultCh {
		if res.image != nil {
			if result[res.slideIndex] == nil {
				result[res.slideIndex] = &currentImageData{
					currentImages:           []*Image{},
					currentImageObjectIDMap: map[*Image]string{},
				}
			}

			data := result[res.slideIndex]
			images := &data.currentImages
			if res.inPlaceholder {
				images = &data.placedImages
			}
			// Resize the slice if needed
			if len(*images) <= res.imageIndex {
				newSlice := make([]*Image, res.imageIndex+1)
				copy(newSlice, *images)
				*images = newSlice
			}

			// Place image at the correct index
			(*images)[res.imageIndex] = res.image
			if !res.inPlaceholder {
				data.currentImageObjectIDMap[res.image] = res.objectID
			}
		}
	}

	d.logger.Info("preloaded current images")
	return result, nil
}

// imagesKeptOnSlide reports which images of the action's slide prepareToApplyPage will leave as they are,
// so that only the images it places get uploaded.
func (d *Deck) imagesKeptOnSlide(action *action, current *currentImageData) []bool {
	keep := make([]bool, len(action.slide.Images))
	if action.actionType != actionTypeUpdate || current == nil || action.index >= len(d.presentation.Slides) {
		return keep
	}
	page := d.presentation.Slides[action.index]
	layout, ok := d.layoutMap()[action.slide.Layout]
	if !ok || page.SlideProperties == nil || page.SlideProperties.LayoutObjectId != layout.ObjectId {
		// A layout change replaces the page elements, so the current images say nothing about what stays.
		return keep
	}
	var placeholderCount int
	for _, element := range page.PageElements {
		if element.Image != nil && element.Image.Placeholder != nil {
			placeholderCount++
		}
	}
	keep, _ = planOutsideImages(action.slide.Images, placeholderCount, current.placedImages, current.currentImages)
	return keep
}

func imageLink(img *slides.Image) string {
	if img.ImageProperties != nil && img.ImageProperties.Link != nil {
		return img.ImageProperties.Link.Url
	}
	return ""
}

// uploadedImageInfo holds information about uploaded images for cleanup.
type uploadedImageInfo struct {
	uploadedID string
	image      *Image
}

// startUploadingImages starts uploading new images asynchronously and returns a channel for cleanup.
func (d *Deck) startUploadingImages(
	ctx context.Context, actions []*action, currentImages map[int]*currentImageData) <-chan uploadedImageInfo {

	// Collect all images that need uploading
	var imagesToUpload []*Image

	for _, action := range actions {
		switch action.actionType {
		case actionTypeUpdate, actionTypeAppend:
			if action.slide == nil {
				continue
			}
			keep := d.imagesKeptOnSlide(action, currentImages[action.index])
			for i, image := range action.slide.Images {
				if !keep[i] && image.IsUploadNeeded() && !slices.Contains(imagesToUpload, image) {
					imagesToUpload = append(imagesToUpload, image)
				}
			}
		}
	}

	// Create channel for uploaded image IDs
	uploadedCh := make(chan uploadedImageInfo, len(imagesToUpload))
	if len(imagesToUpload) == 0 {
		close(uploadedCh)
		return uploadedCh
	}
	d.logger.Info("starting image upload", slog.Int("count", len(imagesToUpload)))

	// Mark all images as upload in progress
	for _, image := range imagesToUpload {
		image.StartUpload()
	}

	// Start uploading images asynchronously
	go func() {
		// Process images in parallel
		sem := semaphore.NewWeighted(maxPreloadWorkersNum)
		eg, ctx := errgroup.WithContext(ctx)

		for _, image := range imagesToUpload {
			eg.Go(func() error {
				if err := sem.Acquire(ctx, 1); err != nil {
					// Context canceled, set upload error on remaining images
					image.SetUploadResult("", err)
					return err
				}
				defer sem.Release(1)

				// Upload image to Google Drive
				df := &drive.File{
					Name:     fmt.Sprintf("________tmp-for-deck-%s", time.Now().Format(time.RFC3339)),
					MimeType: string(image.mimeType),
				}
				if d.folderID != "" {
					df.Parents = []string{d.folderID}
				}
				uploaded, err := d.driveSrv.Files.Create(df).Media(bytes.NewBuffer(image.Bytes())).SupportsAllDrives(true).Do()
				if err != nil {
					image.SetUploadResult("", fmt.Errorf("failed to upload image: %w", err))
					return err
				}
				defer func() {
					if err != nil {
						// Clean up uploaded file on error
						if deleteErr := d.deleteOrTrashFile(ctx, uploaded.Id); deleteErr != nil {
							err = errors.Join(err, deleteErr)
						}
					}
				}()

				// To specify a URL for CreateImageRequest, we must make the webContentURL readable to anyone
				// and configure the necessary permissions for this purpose.
				if err := d.AllowReadingByAnyone(ctx, uploaded.Id); err != nil {
					image.SetUploadResult("", fmt.Errorf("failed to set permission for image: %w", err))
					return err
				}

				// Get webContentLink
				f, err := d.driveSrv.Files.Get(uploaded.Id).Fields("webContentLink").SupportsAllDrives(true).Do()
				if err != nil {
					image.SetUploadResult("", fmt.Errorf("failed to get webContentLink for image: %w", err))
					return err
				}

				if f.WebContentLink == "" {
					image.SetUploadResult("", fmt.Errorf("webContentLink is empty for image: %s", uploaded.Id))
					return err
				}

				// Set successful upload result
				image.SetUploadResult(f.WebContentLink, nil)

				uploadedCh <- uploadedImageInfo{uploadedID: uploaded.Id, image: image}
				return nil
			})
		}

		// Wait for all workers to complete
		if err := eg.Wait(); err != nil {
			d.logger.Error("failed to upload images", slog.Any("error", err))
		}
		// Close the channel when all uploads are done
		close(uploadedCh)
	}()

	return uploadedCh
}

// cleanupUploadedImages deletes uploaded images in parallel.
func (d *Deck) cleanupUploadedImages(ctx context.Context, uploadedCh <-chan uploadedImageInfo) error {
	sem := semaphore.NewWeighted(maxPreloadWorkersNum)
	var wg sync.WaitGroup

	for {
		select {
		case info, ok := <-uploadedCh:
			if !ok {
				// Channel closed, wait for all deletions to complete
				wg.Wait()
				return nil
			}
			// Try to acquire semaphore
			if err := sem.Acquire(ctx, 1); err != nil {
				return fmt.Errorf("failed to acquire semaphore: %w", err)
			}

			wg.Add(1)
			go func(info uploadedImageInfo) {
				defer func() {
					sem.Release(1)
					wg.Done()
				}()

				// Delete uploaded image from Google Drive
				// Note: We only log errors here instead of returning them to ensure
				// all images are attempted to be deleted. A single deletion failure
				// should not prevent cleanup of other successfully uploaded images.
				if err := d.deleteOrTrashFile(ctx, info.uploadedID); err != nil {
					d.logger.Error("failed to delete uploaded image",
						slog.String("id", info.uploadedID),
						slog.Any("error", err))
				}
			}(info)

		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
