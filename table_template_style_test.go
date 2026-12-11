package deck

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/api/slides/v1"
)

func TestTemplateTextStyleChangeUpdatesTable(t *testing.T) {
	t.Parallel()

	red := &slides.OptionalColor{OpaqueColor: &slides.OpaqueColor{RgbColor: &slides.RgbColor{Red: 1}}}
	blue := &slides.OptionalColor{OpaqueColor: &slides.OpaqueColor{RgbColor: &slides.RgbColor{Blue: 1}}}
	baseStyle := func() *slides.TextStyle {
		return &slides.TextStyle{ForegroundColor: red, FontFamily: "Roboto", FontSize: &slides.Dimension{Magnitude: 12, Unit: "PT"}}
	}
	template := func(modify func(*slides.TextStyle)) *TableStyle {
		header := baseStyle()
		header.Bold = true
		data := baseStyle()
		modify(header)
		modify(data)
		return &TableStyle{
			HeaderFirstCol:  &TableCellStyle{TextStyle: header},
			HeaderOtherCols: &TableCellStyle{TextStyle: header},
			DataFirstCol:    &TableCellStyle{TextStyle: data},
			DataOtherCols:   &TableCellStyle{TextStyle: data},
		}
	}
	table := &Table{Rows: []*TableRow{
		{Cells: []*TableCell{
			{IsHeader: true, Fragments: []*Fragment{{Value: "Name"}}},
			{IsHeader: true, Fragments: []*Fragment{{Value: "Value"}}},
		}},
		{Cells: []*TableCell{
			{Fragments: []*Fragment{{Value: "plain"}}},
			{Fragments: []*Fragment{
				{Value: "a "}, {Value: "bold", Bold: true}, {Value: " "},
				{Value: "link", Link: "https://example.com"}, {Value: " "}, {Value: "code", Code: true},
			}},
		}},
	}}

	tests := []struct {
		name       string
		modify     func(*slides.TextStyle)
		wantUpdate bool
	}{
		{name: "template unchanged", modify: func(*slides.TextStyle) {}},
		{name: "font color changed", modify: func(s *slides.TextStyle) { s.ForegroundColor = blue }, wantUpdate: true},
		{name: "font family changed", modify: func(s *slides.TextStyle) { s.FontFamily = "Lato" }, wantUpdate: true},
		{name: "font size changed", modify: func(s *slides.TextStyle) { s.FontSize = &slides.Dimension{Magnitude: 18, Unit: "PT"} }, wantUpdate: true},
		{name: "underline added", modify: func(s *slides.TextStyle) { s.Underline = true }, wantUpdate: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			applied := (&Deck{tableStyle: template(func(*slides.TextStyle) {})}).renderTable(table)
			current := readBackTable(t, applied, len(table.Rows), len(table.Rows[0].Cells))
			d := &Deck{tableStyle: template(tt.modify)}

			requests, err := d.handleTableUpdates("slide", d.renderTables([]*Table{table}), []*slides.PageElement{{
				ObjectId: "table", Description: descriptionTableFromMarkdown, Table: current,
			}})
			if err != nil {
				t.Fatal(err)
			}
			if got := len(requests) > 0; got != tt.wantUpdate {
				t.Fatalf("table update requested: got %v, want %v", got, tt.wantUpdate)
			}

			before := Slides{convertToSlide(&slides.Page{PageElements: []*slides.PageElement{{
				ObjectId: "table", Description: descriptionTableFromMarkdown, Table: current,
			}}}, nil)}
			after := Slides{{Tables: []*Table{table}}}
			actions, err := generateActionsWithTableStyles(before, after, func(_ int, tables []*Table) []*tableRender {
				return d.renderTables(tables)
			})
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantUpdate {
				if len(actions) != 1 || actions[0].actionType != actionTypeUpdate {
					t.Fatalf("expected one update, got %v", toActionLogs(actions))
				}
			} else if len(actions) != 0 {
				t.Fatalf("unchanged template produced actions: %v", toActionLogs(actions))
			}

			rendered := &Slide{Tables: []*Table{table}, renderedTables: d.renderTables([]*Table{table})}
			if got := getSimilarity(before[0], rendered); got != 500 {
				t.Fatalf("similarity with unchanged Markdown: got %d, want 500 so that slide pairing is unaffected", got)
			}

			notDeckCreated := Slides{convertToSlide(&slides.Page{PageElements: []*slides.PageElement{{
				ObjectId: "table", Description: "edited alt text", Table: current,
			}}}, nil)}
			actions, err = generateActionsWithTableStyles(notDeckCreated, after, func(_ int, tables []*Table) []*tableRender {
				return d.renderTables(tables)
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(actions) != 0 {
				t.Fatalf("table not created by deck produced actions: %v", toActionLogs(actions))
			}
		})
	}
}

func TestTemplateTextStylesComparedByTablePosition(t *testing.T) {
	t.Parallel()

	deckWithFont := func(fontFamily string) *Deck {
		style := &slides.TextStyle{FontFamily: fontFamily}
		return &Deck{tableStyle: &TableStyle{
			HeaderFirstCol:  &TableCellStyle{TextStyle: style},
			HeaderOtherCols: &TableCellStyle{TextStyle: style},
			DataFirstCol:    &TableCellStyle{TextStyle: style},
			DataOtherCols:   &TableCellStyle{TextStyle: style},
		}}
	}
	d := deckWithFont("Roboto")
	row := func(header bool, values ...string) *TableRow {
		r := &TableRow{}
		for _, v := range values {
			r.Cells = append(r.Cells, &TableCell{IsHeader: header, Fragments: []*Fragment{{Value: v}}})
		}
		return r
	}
	notDeckCreated := &Table{Rows: []*TableRow{row(true, "A", "B"), row(false, "1", "2"), row(false, "3", "4")}}
	deckCreated := &Table{Rows: []*TableRow{row(true, "C", "D"), row(false, "5", "6")}}
	readBack := func(table *Table) *slides.Table {
		return readBackTable(t, d.renderTable(table), len(table.Rows), len(table.Rows[0].Cells))
	}

	slideWith := func(firstDescription string) Slides {
		return Slides{convertToSlide(&slides.Page{PageElements: []*slides.PageElement{
			{ObjectId: "first", Description: firstDescription, Table: readBack(notDeckCreated)},
			{ObjectId: "second", Description: descriptionTableFromMarkdown, Table: readBack(deckCreated)},
		}}, nil)}
	}
	after := Slides{{Tables: []*Table{notDeckCreated, deckCreated}}}

	tests := []struct {
		name             string
		firstDescription string
		fontFamily       string
		wantUpdate       bool
	}{
		{name: "template unchanged", firstDescription: "edited alt text", fontFamily: "Roboto"},
		// handleTableUpdates would recreate the tables of a slide that also holds a table deck did not create.
		{name: "template changed with a table deck did not create", firstDescription: "edited alt text", fontFamily: "Lato"},
		{name: "template changed with only deck-created tables", firstDescription: descriptionTableFromMarkdown, fontFamily: "Lato", wantUpdate: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			changed := deckWithFont(tt.fontFamily)
			actions, err := generateActionsWithTableStyles(slideWith(tt.firstDescription), after, func(_ int, tables []*Table) []*tableRender {
				return changed.renderTables(tables)
			})
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantUpdate {
				if len(actions) != 1 || actions[0].actionType != actionTypeUpdate {
					t.Fatalf("expected one update, got %v", toActionLogs(actions))
				}
			} else if len(actions) != 0 {
				t.Fatalf("unexpected actions: %v", toActionLogs(actions))
			}
		})
	}
}

// readBackTable returns the table Google Slides reads back after applying the rendered requests
// to an empty table. Like the API, it reports fully resolved styles, including properties the
// requests never set, and setting a link underlines the text and gives it the hyperlink color.
func readBackTable(t *testing.T, r *tableRender, rows, cols int) *slides.Table {
	t.Helper()

	type cell struct {
		text      string
		styles    []slides.TextStyle
		alignment string
	}
	cells := make([][]cell, rows)
	for i := range cells {
		cells[i] = make([]cell, cols)
	}
	for _, request := range r.requests {
		switch {
		case request.InsertText != nil:
			c := &cells[request.InsertText.CellLocation.RowIndex][request.InsertText.CellLocation.ColumnIndex]
			c.text = request.InsertText.Text
			for range c.text {
				c.styles = append(c.styles, slides.TextStyle{
					FontFamily:         "Arial",
					FontSize:           &slides.Dimension{Magnitude: 14, Unit: "PT"},
					WeightedFontFamily: &slides.WeightedFontFamily{FontFamily: "Arial", Weight: 400},
					BaselineOffset:     "NONE",
				})
			}
		case request.UpdateTextStyle != nil:
			u := request.UpdateTextStyle
			c := &cells[u.CellLocation.RowIndex][u.CellLocation.ColumnIndex]
			fields := strings.Split(u.Fields, ",")
			if slices.Contains(fields, "link") {
				if !slices.Contains(fields, "underline") {
					fields = append(fields, "underline")
				}
				if !slices.Contains(fields, "foregroundColor") {
					fields = append(fields, "foregroundColor")
				}
			}
			for i := *u.TextRange.StartIndex; i < *u.TextRange.EndIndex; i++ {
				for _, field := range fields {
					setTextStyleField(t, &c.styles[i], u.Style, field)
				}
			}
		case request.UpdateParagraphStyle != nil:
			u := request.UpdateParagraphStyle
			cells[u.CellLocation.RowIndex][u.CellLocation.ColumnIndex].alignment = u.Style.Alignment
		}
	}

	table := &slides.Table{}
	for _, row := range cells {
		tableRow := &slides.TableRow{}
		for _, c := range row {
			elements := []*slides.TextElement{{
				ParagraphMarker: &slides.ParagraphMarker{Style: &slides.ParagraphStyle{Alignment: c.alignment}},
			}}
			for start := 0; start < len(c.text); {
				end := start + 1
				for end < len(c.text) && reflect.DeepEqual(c.styles[start], c.styles[end]) {
					end++
				}
				style := c.styles[start]
				elements = append(elements, &slides.TextElement{
					StartIndex: int64(start),
					EndIndex:   int64(end),
					TextRun:    &slides.TextRun{Content: c.text[start:end], Style: &style},
				})
				start = end
			}
			last := elements[len(elements)-1]
			last.EndIndex++
			last.TextRun.Content += "\n"
			tableRow.TableCells = append(tableRow.TableCells, &slides.TableCell{Text: &slides.TextContent{TextElements: elements}})
		}
		table.TableRows = append(table.TableRows, tableRow)
	}
	return table
}

func setTextStyleField(t *testing.T, dst, src *slides.TextStyle, field string) {
	t.Helper()

	switch field {
	case "":
		// mergeFields leaves an empty field when it starts from no fields.
	case "bold":
		dst.Bold = src.Bold
	case "italic":
		dst.Italic = src.Italic
	case "underline":
		dst.Underline = src.Underline || src.Link != nil
	case "strikethrough":
		dst.Strikethrough = src.Strikethrough
	case "fontFamily":
		dst.FontFamily = src.FontFamily
		dst.WeightedFontFamily = &slides.WeightedFontFamily{FontFamily: src.FontFamily, Weight: 400}
	case "fontSize":
		dst.FontSize = src.FontSize
	case "baselineOffset":
		dst.BaselineOffset = src.BaselineOffset
	case "backgroundColor":
		dst.BackgroundColor = src.BackgroundColor
	case "foregroundColor":
		dst.ForegroundColor = src.ForegroundColor
		if src.ForegroundColor == nil && src.Link != nil {
			dst.ForegroundColor = &slides.OptionalColor{OpaqueColor: &slides.OpaqueColor{ThemeColor: "HYPERLINK"}}
		}
	case "link":
		dst.Link = src.Link
	default:
		t.Fatalf("unsupported text style field %q", field)
	}
}
