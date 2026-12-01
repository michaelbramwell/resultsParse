package main

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-pdf/fpdf"
)

type rgb struct{ r, g, b int }

// Light-mode tokens from the dataviz reference palette; series slots validated as a set.
var (
	inkPrimary   = rgb{25, 25, 25}
	inkSecondary = rgb{102, 102, 102}
	gridline     = rgb{231, 231, 231}
	baseline     = rgb{194, 194, 194}
	plane        = rgb{249, 249, 249}
	white        = rgb{255, 255, 255}
	series1      = rgb{37, 125, 224} // blue
	series2      = rgb{244, 114, 48} // orange
	series3      = rgb{0, 184, 148}  // aqua
)

var genderColors = [nGenders]rgb{series1, series2, series3}

const (
	pageW, pageH = 210.0, 297.0
	margin       = 18.0
	contentW     = pageW - 2*margin
	footerSpace  = 14.0
	barThick     = 5.5 // < 24px
	dataEndR     = 1.0 // ~4px rounded data end
	surfaceGap   = 0.6 // ~2px between touching fills
	ptToMM       = 0.3528
)

type doc struct {
	*fpdf.Fpdf
	tr func(string) string
}

func (d *doc) fill(c rgb)   { d.SetFillColor(c.r, c.g, c.b) }
func (d *doc) ink(c rgb)    { d.SetTextColor(c.r, c.g, c.b) }
func (d *doc) stroke(c rgb) { d.SetDrawColor(c.r, c.g, c.b) }

func (d *doc) font(style string, size float64) { d.SetFont("Helvetica", style, size) }

func (d *doc) width(s string) float64 { return d.GetStringWidth(d.tr(s)) }

// textMid draws s vertically centred on midY; align is "L", "R" or "C" relative to x.
func (d *doc) textMid(x, midY float64, s, align string) {
	size, _ := d.GetFontSize()
	w := d.width(s)
	switch align {
	case "R":
		x -= w
	case "C":
		x -= w / 2
	}
	d.Text(x, midY+size*ptToMM*0.35, d.tr(s))
}

// ensure starts a new page when h mm won't fit above the footer.
func (d *doc) ensure(h float64) {
	if d.GetY()+h > pageH-footerSpace {
		d.AddPage()
	}
}

// heading keeps the title with the first need mm of its section.
func (d *doc) heading(s string, need float64) {
	d.ensure(need)
	d.Ln(4)
	d.font("B", 13)
	d.ink(inkPrimary)
	d.CellFormat(contentW, 7, d.tr(s), "", 1, "L", false, 0, "")
}

func (d *doc) caption(s string) {
	d.font("", 9)
	d.ink(inkSecondary)
	d.MultiCell(contentW, 4.5, d.tr(s), "", "L", false)
	d.Ln(2)
}

// barH draws a horizontal bar growing right from x, rounded only at its data end.
func (d *doc) barH(x, y, w, h float64, c rgb, roundRight bool) {
	if w <= 0 {
		return
	}
	d.fill(c)
	if roundRight && w > 2*dataEndR {
		d.RoundedRect(x, y, w, h, dataEndR, "23", "F")
		return
	}
	d.Rect(x, y, w, h, "F")
}

func (d *doc) legend(items []string, colors []rgb) {
	d.font("", 8.5)
	d.ink(inkSecondary)
	x, y := margin, d.GetY()+2
	for i, name := range items {
		d.fill(colors[i])
		d.RoundedRect(x, y, 3, 3, 0.6, "1234", "F")
		d.textMid(x+4.5, y+1.5, name, "L")
		x += 4.5 + d.width(name) + 6
	}
	d.SetY(y + 6)
}

// hbars: one series, ranked, value printed past each bar end.
func (d *doc) hbars(labels, valueText []string, vals []int, c rgb) {
	const band = 9.0
	d.font("", 9)
	labelW := 0.0
	for _, l := range labels {
		labelW = max(labelW, d.width(l))
	}
	labelW = math.Min(labelW+4, 70)
	x0 := margin + labelW
	plotW := contentW - labelW - 30
	maxV := 0
	for _, v := range vals {
		maxV = max(maxV, v)
	}
	d.ensure(band*float64(len(vals)) + 4)
	y := d.GetY()
	for i, v := range vals {
		mid := y + band*float64(i) + band/2
		d.ink(inkPrimary)
		d.textMid(margin, mid, labels[i], "L")
		w := plotW * float64(v) / float64(max(maxV, 1))
		d.barH(x0, mid-barThick/2, w, barThick, c, true)
		d.textMid(x0+w+2, mid, valueText[i], "L")
	}
	d.stroke(baseline)
	d.SetLineWidth(0.25)
	d.Line(x0, y, x0, y+band*float64(len(vals)))
	d.SetY(y + band*float64(len(vals)) + 4)
}

type stackRow struct {
	label     string
	parts     []int
	gapBefore bool
}

// stacked100: one 100% bar per whole, segments split by surface gaps, shares inside when they fit.
func (d *doc) stacked100(rows []stackRow, colors []rgb) {
	const band = 10.0
	d.font("", 9)
	labelW := 0.0
	for _, r := range rows {
		labelW = max(labelW, d.width(r.label))
	}
	labelW = math.Min(labelW+4, 70)
	x0 := margin + labelW
	plotW := contentW - labelW
	h := 0.0
	for _, r := range rows {
		h += band
		if r.gapBefore {
			h += 3
		}
	}
	d.ensure(h + 4)
	y := d.GetY()
	for _, r := range rows {
		if r.gapBefore {
			y += 3
		}
		mid := y + band/2
		d.font("", 9)
		d.ink(inkPrimary)
		d.textMid(margin, mid, r.label, "L")
		total := sum(r.parts)
		if total == 0 {
			d.ink(inkSecondary)
			d.textMid(x0, mid, "Not recorded", "L")
			y += band
			continue
		}
		var nz []int
		for i, p := range r.parts {
			if p > 0 {
				nz = append(nz, i)
			}
		}
		avail := plotW - surfaceGap*float64(len(nz)-1)
		x := x0
		for k, i := range nz {
			w := avail * float64(r.parts[i]) / float64(total)
			d.barH(x, mid-barThick/2, w, barThick, colors[i], k == len(nz)-1)
			label := pct(r.parts[i], total) + "%"
			d.font("B", 7.5)
			if d.width(label)+3 <= w {
				d.ink(white)
				d.textMid(x+w/2, mid, label, "C")
			}
			x += w + surfaceGap
		}
		y += band
	}
	d.SetY(y + 3)
}

func niceStep(raw float64) float64 {
	if raw <= 0 {
		return 1
	}
	mag := math.Pow(10, math.Floor(math.Log10(raw)))
	for _, m := range []float64{1, 2, 5, 10} {
		if raw <= m*mag {
			return m * mag
		}
	}
	return 10 * mag
}

// columns: ordered single-series columns with gridlines; only the peak is labelled.
func (d *doc) columns(labels []string, vals []int, c rgb) {
	const chartH, axisW, xLabelH = 58.0, 12.0, 7.0
	d.ensure(chartH + xLabelH + 4)
	top := d.GetY() + 2
	x0 := margin + axisW
	plotW := contentW - axisW
	maxV, peak := 0, 0
	for i, v := range vals {
		if v > maxV {
			maxV, peak = v, i
		}
	}
	step := niceStep(float64(max(maxV, 1)) / 4)
	ceil := step * math.Ceil(float64(max(maxV, 1))/step)
	bottom := top + chartH
	yOf := func(v float64) float64 { return bottom - chartH*v/ceil }

	d.SetLineWidth(0.2)
	d.font("", 7.5)
	for t := 0.0; t <= ceil+step/2; t += step {
		y := yOf(t)
		if t > 0 {
			d.stroke(gridline)
			d.Line(x0, y, x0+plotW, y)
		}
		d.ink(inkSecondary)
		d.textMid(x0-2, y, comma(int(t)), "R")
	}
	bandW := plotW / float64(len(vals))
	colW := math.Min(bandW*0.55, 6.4)
	for i, v := range vals {
		cx := x0 + bandW*(float64(i)+0.5)
		h := bottom - yOf(float64(v))
		if h > 0 {
			d.fill(c)
			if h > 2*dataEndR {
				d.RoundedRect(cx-colW/2, bottom-h, colW, h, dataEndR, "12", "F")
			} else {
				d.Rect(cx-colW/2, bottom-h, colW, h, "F")
			}
		}
		d.font("", 8)
		d.ink(inkSecondary)
		d.textMid(cx, bottom+xLabelH/2, labels[i], "C")
		if i == peak {
			d.ink(inkPrimary)
			d.textMid(cx, bottom-h-3, comma(v), "C")
		}
	}
	d.stroke(baseline)
	d.SetLineWidth(0.25)
	d.Line(x0, bottom, x0+plotW, bottom)
	d.SetY(bottom + xLabelH + 3)
}

// pyramid: males extend left, females right, youngest band at the bottom.
func (d *doc) pyramid(bands []string, left, right []int, lc, rc rgb) {
	const band, centreW, tickH = 7.5, 18.0, 6.0
	n := len(bands)
	d.ensure(band*float64(n) + tickH + 6)
	top := d.GetY() + 2
	sideW := (contentW - centreW) / 2
	cxL := margin + sideW
	cxR := cxL + centreW
	maxV := 0
	for i := range bands {
		maxV = max(maxV, left[i], right[i])
	}
	step := niceStep(float64(max(maxV, 1)) / 3)
	ceil := step * math.Ceil(float64(max(maxV, 1))/step)
	scale := (sideW - 2) / ceil
	bottom := top + band*float64(n)

	d.SetLineWidth(0.2)
	d.font("", 7.5)
	for t := step; t <= ceil+step/2; t += step {
		for _, x := range []float64{cxL - t*scale, cxR + t*scale} {
			d.stroke(gridline)
			d.Line(x, top, x, bottom)
			d.ink(inkSecondary)
			d.textMid(x, bottom+tickH/2, comma(int(t)), "C")
		}
	}
	for i := range bands {
		row := n - 1 - i // youngest at the bottom
		mid := top + band*float64(row) + band/2
		d.font("", 8)
		d.ink(inkPrimary)
		d.textMid(cxL+centreW/2, mid, bands[i], "C")
		if w := float64(left[i]) * scale; w > 0 {
			d.fill(lc)
			if w > 2*dataEndR {
				d.RoundedRect(cxL-w, mid-barThick/2, w, barThick, dataEndR, "14", "F")
			} else {
				d.Rect(cxL-w, mid-barThick/2, w, barThick, "F")
			}
		}
		d.barH(cxR, mid-barThick/2, float64(right[i])*scale, barThick, rc, true)
	}
	d.stroke(baseline)
	d.SetLineWidth(0.25)
	d.Line(cxL, top, cxL, bottom)
	d.Line(cxR, top, cxR, bottom)
	d.SetY(bottom + tickH + 4)
}

// table: header row, hairline separators, repeats the header across page breaks.
func (d *doc) table(cols []string, widths []float64, rows [][]string, boldFrom int) {
	const rowH = 6.0
	header := func() {
		d.font("B", 8.5)
		d.ink(inkSecondary)
		y := d.GetY()
		x := margin
		for i, c := range cols {
			align := "R"
			if i == 0 {
				align = "L"
			}
			d.SetXY(x, y)
			d.CellFormat(widths[i], rowH, d.tr(c), "", 0, align, false, 0, "")
			x += widths[i]
		}
		d.stroke(baseline)
		d.SetLineWidth(0.25)
		d.Line(margin, y+rowH, margin+sum64(widths), y+rowH)
		d.SetY(y + rowH)
	}
	d.ensure(rowH * 3)
	header()
	for r, row := range rows {
		if d.GetY()+rowH > pageH-footerSpace {
			d.AddPage()
			header()
		}
		style := ""
		if boldFrom >= 0 && r >= boldFrom {
			style = "B"
		}
		d.font(style, 9)
		d.ink(inkPrimary)
		y := d.GetY()
		x := margin
		for i, c := range row {
			align := "R"
			if i == 0 {
				align = "L"
			}
			d.SetXY(x, y)
			d.CellFormat(widths[i], rowH, d.tr(c), "", 0, align, false, 0, "")
			x += widths[i]
		}
		d.stroke(gridline)
		d.SetLineWidth(0.2)
		d.Line(margin, y+rowH, margin+sum64(widths), y+rowH)
		d.SetY(y + rowH)
	}
	d.Ln(3)
}

func (d *doc) tiles(labels, values, notes []string) {
	const gap, h = 4.0, 24.0
	w := (contentW - gap*float64(len(labels)-1)) / float64(len(labels))
	y := d.GetY()
	for i := range labels {
		x := margin + (w+gap)*float64(i)
		d.fill(plane)
		d.RoundedRect(x, y, w, h, 2, "1234", "F")
		d.font("", 8.5)
		d.ink(inkSecondary)
		d.textMid(x+4, y+5.5, labels[i], "L")
		d.font("B", 18)
		d.ink(inkPrimary)
		d.textMid(x+4, y+13, values[i], "L")
		d.font("", 7.5)
		d.ink(inkSecondary)
		d.textMid(x+4, y+19.5, notes[i], "L")
	}
	d.SetY(y + h + 4)
}

func sum64(xs []float64) float64 {
	t := 0.0
	for _, x := range xs {
		t += x
	}
	return t
}

func comma(n int) string {
	s := strconv.Itoa(n)
	if n < 0 {
		return "-" + comma(-n)
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func countPct(n, of int) string {
	if of == 0 {
		return "-"
	}
	return fmt.Sprintf("%s (%s%%)", comma(n), pct(n, of))
}

func fmtAge(v float64, ok bool) string {
	if !ok {
		return "-"
	}
	return strconv.FormatFloat(v, 'f', 1, 64)
}

func renderReport(w io.Writer, festival string, events []eventStats, total eventStats, rec reconciliation, now time.Time) error {
	pdf := fpdf.New("P", "mm", "A4", "")
	d := &doc{Fpdf: pdf, tr: pdf.UnicodeTranslatorFromDescriptor("")}
	pdf.SetMargins(margin, margin, margin)
	pdf.SetAutoPageBreak(true, footerSpace)
	pdf.SetTitle(festival+" participation report", true)
	pdf.SetCreator("resultsparse", true)
	pdf.SetCreationDate(now)
	pdf.SetModificationDate(now)
	pdf.SetFooterFunc(func() {
		pdf.SetY(-12)
		d.font("", 7.5)
		d.ink(inkSecondary)
		pdf.CellFormat(contentW/2, 4, d.tr(festival+" · Participation report"), "", 0, "L", false, 0, "")
		pdf.CellFormat(contentW/2, 4, fmt.Sprintf("Page %d", pdf.PageNo()), "", 0, "R", false, 0, "")
	})

	solo := total.solo()
	aged := len(total.ages)

	pdf.AddPage()
	d.font("B", 20)
	d.ink(inkPrimary)
	pdf.MultiCell(contentW, 9, d.tr(festival), "", "L", false)
	d.font("", 10)
	d.ink(inkSecondary)
	pdf.CellFormat(contentW, 6, d.tr("Participation report · finishers only · generated "+now.Format("2 January 2006")), "", 1, "L", false, 0, "")
	pdf.Ln(5)

	mean, okMean := total.meanAge()
	median, okMed := total.medianAge()
	relayNote := fmt.Sprintf("across %d events", len(events))
	if total.relayRunner > 0 {
		relayNote = fmt.Sprintf("%d events, incl. %s relay", len(events), comma(total.relayRunner))
	}
	d.tiles(
		[]string{"Finishers", "Average age", "Median age", "Female"},
		[]string{comma(total.runners), fmtAge(mean, okMean), fmtAge(median, okMed), pct(total.gender[female], solo) + "%"},
		[]string{relayNote, fmt.Sprintf("%s finishers with age", comma(aged)), "years", fmt.Sprintf("of %s solo finishers", comma(solo))},
	)

	d.heading("Finishers by event", 60)
	ranked := append([]eventStats(nil), events...)
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].runners > ranked[j].runners })
	var labels, valueText []string
	var vals []int
	for _, e := range ranked {
		labels = append(labels, e.name)
		vals = append(vals, e.runners)
		t := comma(e.runners)
		if e.teams > 0 {
			t += fmt.Sprintf(" (%d teams)", e.teams)
		}
		valueText = append(valueText, t)
	}
	d.hbars(labels, valueText, vals, series1)
	var rows [][]string
	for _, e := range events {
		teams := "-"
		if e.teams > 0 {
			teams = comma(e.teams)
		}
		rows = append(rows, []string{e.name, comma(e.runners), pct(e.runners, total.runners) + "%", teams})
	}
	teams := "-"
	if total.teams > 0 {
		teams = comma(total.teams)
	}
	rows = append(rows, []string{"All events", comma(total.runners), "100.0%", teams})
	d.table([]string{"Event", "Finishers", "Share", "Relay teams"}, []float64{94, 28, 26, 26}, rows, len(rows)-1)

	d.heading("Gender split", 120)
	d.caption("Solo finishers. Relay team members' genders were not recorded, so relay events show as not recorded.")
	d.legend(genderNames[:], genderColors[:])
	var srows []stackRow
	for _, e := range events {
		srows = append(srows, stackRow{label: e.name, parts: e.gender[:]})
	}
	srows = append(srows, stackRow{label: "All events", parts: total.gender[:], gapBefore: true})
	d.stacked100(srows, genderColors[:])
	rows = nil
	for _, e := range append(append([]eventStats(nil), events...), total) {
		s := e.solo()
		rows = append(rows, []string{e.name, countPct(e.gender[female], s), countPct(e.gender[male], s), countPct(e.gender[unknownGender], s), comma(s)})
	}
	d.table([]string{"Event", "Female", "Male", "Unknown", "Solo finishers"}, []float64{58, 30, 30, 30, 26}, rows, len(rows)-1)

	d.heading("Age", 150)
	excluded := "1 finisher had no usable age and is excluded"
	if total.noAge != 1 {
		excluded = comma(total.noAge) + " finishers had no usable age and are excluded"
	}
	d.caption(fmt.Sprintf("Solo finishers with a recorded age (%s). %s; relay members' ages were not recorded.", comma(aged), excluded))
	d.columns(ageBands, total.bands, series1)
	cols := []string{"Age band"}
	for _, e := range events {
		cols = append(cols, e.id.label) // short filename label; full names don't fit narrow columns
	}
	cols = append(cols, "All events")
	widths := []float64{30}
	rest := (contentW - 30) / float64(len(cols)-1)
	for range cols[1:] {
		widths = append(widths, rest)
	}
	all := append(append([]eventStats(nil), events...), total)
	rows = nil
	for b, band := range ageBands {
		row := []string{band}
		for _, e := range all {
			if e.solo() == 0 {
				row = append(row, "-") // relay: not recorded, not zero
				continue
			}
			row = append(row, comma(e.bands[b]))
		}
		rows = append(rows, row)
	}
	avgRow, medRow := []string{"Average age"}, []string{"Median age"}
	for _, e := range all {
		m, ok := e.meanAge()
		avgRow = append(avgRow, fmtAge(m, ok))
		md, okMd := e.medianAge()
		medRow = append(medRow, fmtAge(md, okMd))
	}
	rows = append(rows, avgRow, medRow)
	d.font("B", 8.5)
	for i, c := range cols {
		cols[i] = truncate(d, c, widths[i]-1)
	}
	d.table(cols, widths, rows, len(ageBands))

	d.heading("Gender by age band", 165)
	d.caption(fmt.Sprintf("Solo finishers with a recorded age. Unknown gender (%s) is shown in the table only.", comma(sum(total.genderBands[unknownGender]))))
	d.legend([]string{"Male", "Female"}, []rgb{genderColors[male], genderColors[female]})
	d.pyramid(ageBands, total.genderBands[male], total.genderBands[female], genderColors[male], genderColors[female])
	rows = nil
	for b, band := range ageBands {
		f, m, u := total.genderBands[female][b], total.genderBands[male][b], total.genderBands[unknownGender][b]
		rows = append(rows, []string{band, comma(f), comma(m), comma(u), comma(f + m + u)})
	}
	rows = append(rows, []string{"All ages", comma(sum(total.genderBands[female])), comma(sum(total.genderBands[male])), comma(sum(total.genderBands[unknownGender])), comma(aged)})
	d.table([]string{"Age band", "Female", "Male", "Unknown", "Total"}, []float64{58, 29, 29, 29, 29}, rows, len(rows)-1)

	var timing string
	switch {
	case len(rec.problems) > 0:
		timing = "• CHECK BEFORE USE: some counts differ from the timing system's own totals: " + strings.Join(rec.problems, "; ") + "."
	case rec.checked == rec.events:
		timing = "• Finisher and gender counts match the timing system's own totals (Pos/Count, Gender Pos/Count) for every event."
	case rec.checked > 0:
		timing = fmt.Sprintf("• Finisher and gender counts match the timing system's own totals for %d of %d events; the others carry no timing totals to compare.", rec.checked, rec.events)
	default:
		timing = "• The results files carry no timing-system totals, so counts could not be cross-checked."
	}
	d.heading("Notes", 40)
	d.caption(strings.Join([]string{
		timing,
		`• Participants are finishers: Finish Status "Finished". Pre-race withdrawals, in-race withdrawals, queries and unofficial finishers are excluded.`,
		"• Relay finishers count as runners (team size × finishing teams). Member age and gender were not recorded, so relay runners are excluded from gender and age breakdowns.",
		"• Ages are as recorded in the results files; values outside 1-100 (usually a missing date of birth) count as not recorded.",
		"• Each event uses its most recently converted results file.",
	}, "\n"))

	if err := pdf.Error(); err != nil {
		return err
	}
	return pdf.Output(w)
}

// truncate shortens a header to fit its column, ending with "..".
func truncate(d *doc, s string, w float64) string {
	if d.width(s) <= w {
		return s
	}
	for len(s) > 1 && d.width(s+"..") > w {
		s = s[:len(s)-1]
	}
	return strings.TrimSpace(s) + ".."
}
