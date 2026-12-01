package main

import (
	"bufio"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/xuri/excelize/v2"
	"golang.org/x/text/unicode/norm"
)

const dirTimeFormat = "20060102-150405"

var excelExts = map[string]bool{".xlsx": true, ".xlsm": true, ".xltx": true, ".xltm": true}

type result struct {
	src      string
	outDir   string
	csvs     []string
	rows     int
	took     time.Duration
	warnings []string
	err      error
}

// isCandidate reports whether a file in the drop folder should be picked up.
func isCandidate(path string) bool {
	name := filepath.Base(path)
	if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "~$") {
		return false
	}
	ext := strings.ToLower(filepath.Ext(name))
	return excelExts[ext] || ext == ".xls"
}

// slugify turns "Report Fremantle - 1 - Half v1" into "report-fremantle-1-half-v1".
func slugify(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range norm.NFD.String(s) {
		switch {
		case unicode.Is(unicode.Mn, r):
			// drops accents left behind by NFD, so "é" becomes "e"
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(unicode.ToLower(r))
			dash = false
		default:
			dash = true
		}
	}
	return b.String()
}

func fileSlug(src string) string {
	if s := slugify(strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))); s != "" {
		return s
	}
	return "results"
}

// makeUniqueDir creates dir, or dir-2, dir-3… if the same name was dropped twice in one second.
func makeUniqueDir(dir string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", err
	}
	for i := 1; ; i++ {
		cand := dir
		if i > 1 {
			cand = fmt.Sprintf("%s-%d", dir, i)
		}
		err := os.Mkdir(cand, 0o755)
		if err == nil {
			return cand, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
}

// waitStable blocks until the file stops growing, so half-copied files aren't opened.
func waitStable(path string, timeout time.Duration) error {
	var lastSize int64 = -1
	var lastMod time.Time
	deadline := time.Now().Add(timeout)
	for {
		fi, err := os.Stat(path)
		if err != nil {
			return err
		}
		if fi.Size() > 0 && fi.Size() == lastSize && fi.ModTime().Equal(lastMod) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("file still changing after %s", timeout)
		}
		lastSize, lastMod = fi.Size(), fi.ModTime()
		time.Sleep(300 * time.Millisecond)
	}
}

// convertFile writes verified CSVs into a new dated folder and archives the workbook there.
// On failure the folder gets a -failed suffix and an errors.txt.
func convertFile(src, outRoot string, raw bool) result {
	start := time.Now()
	res := result{src: src}
	lg := slog.With("file", filepath.Base(src))
	base := fileSlug(src)

	dir, err := makeUniqueDir(filepath.Join(outRoot, base+"-"+start.Format(dirTimeFormat)))
	if err != nil {
		res.err = fmt.Errorf("create output folder: %w", err)
		res.took = time.Since(start)
		return res
	}
	res.outDir = dir
	lg.Debug("output folder created", "dir", dir)

	res.err = safely(lg, func() error { return convertInto(src, dir, base, raw, &res, lg) })

	if res.err == nil && len(res.csvs) > 0 {
		problems, err := writeEventStats(src, res.csvs[0])
		if err != nil {
			lg.Warn("event stats skipped", "err", err)
			res.warnings = append(res.warnings, "stats: "+err.Error())
		}
		for _, p := range problems {
			lg.Warn("stats disagree with timing system", "detail", p)
			res.warnings = append(res.warnings, "timing check: "+p)
		}
	}

	if res.err != nil {
		failed := dir + "-failed"
		if err := os.Rename(dir, failed); err != nil {
			lg.Warn("could not mark output folder as failed", "err", err)
		} else {
			res.outDir = failed
		}
		note := fmt.Sprintf("source: %s\ntime:   %s\nerror:  %v\n", filepath.Base(src), start.Format(time.RFC3339), res.err)
		if err := os.WriteFile(filepath.Join(res.outDir, "errors.txt"), []byte(note), 0o644); err != nil {
			lg.Warn("could not write errors.txt", "err", err)
		}
	}

	if err := moveFile(src, filepath.Join(res.outDir, filepath.Base(src))); err != nil {
		res.err = errors.Join(res.err, fmt.Errorf("archive original: %w", err))
	}
	res.took = time.Since(start)
	return res
}

func safely(lg *slog.Logger, fn func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			lg.Error("panic during conversion", "panic", p, "stack", string(debug.Stack()))
			err = fmt.Errorf("internal error: %v", p)
		}
	}()
	return fn()
}

func convertInto(src, dir, base string, raw bool, res *result, lg *slog.Logger) error {
	if strings.EqualFold(filepath.Ext(src), ".xls") {
		return errors.New("legacy .xls is not supported; re-save as .xlsx")
	}

	t := time.Now()
	f, err := excelize.OpenFile(src, excelize.Options{RawCellValue: raw, UnzipXMLSizeLimit: 1 << 30})
	if err != nil {
		return fmt.Errorf("open workbook: %w", err)
	}
	defer f.Close()
	sheets := f.GetSheetList()
	lg.Debug("workbook opened", "sheets", len(sheets), "took", time.Since(t))
	if len(sheets) == 0 {
		return errors.New("workbook has no sheets")
	}

	for i, sheet := range sheets {
		name := base + ".csv"
		if len(sheets) > 1 {
			s := slugify(sheet)
			if s == "" {
				s = fmt.Sprintf("sheet%d", i+1)
			}
			name = base + "-" + s + ".csv"
		}
		dst := filepath.Join(dir, name)

		t = time.Now()
		width := sheetWidth(f, sheet)
		st, err := writeSheetCSV(f, sheet, dst, width)
		if err == nil && st.widest > width {
			// non-Excel writers often declare a stale or "A1" range; redo with the real width
			lg.Debug("declared range narrower than data, rewriting", "sheet", sheet, "declared", width, "actual", st.widest)
			st, err = writeSheetCSV(f, sheet, dst, st.widest)
		}
		if err != nil {
			return fmt.Errorf("sheet %q: %w", sheet, err)
		}
		lg.Debug("sheet written", "sheet", sheet, "csv", name, "rows", st.rows, "cols", st.width, "took", time.Since(t))

		t = time.Now()
		warns, err := verifyCSV(dst, st)
		for _, w := range warns {
			lg.Warn("lint", "csv", name, "warning", w)
			res.warnings = append(res.warnings, name+": "+w)
		}
		if err != nil {
			return fmt.Errorf("verify %s: %w", name, err)
		}
		res.csvs = append(res.csvs, dst)
		lg.Debug("sheet verified", "csv", name, "crc32c", fmt.Sprintf("%08x", st.sum), "nonEmptyCells", st.nonEmpty, "took", time.Since(t))
		res.rows += max(st.rows-1, 0)
	}
	return nil
}

func writeSheetCSV(f *excelize.File, sheet, dst string, width int) (sheetStats, error) {
	st := sheetStats{width: width}

	rows, err := f.Rows(sheet)
	if err != nil {
		return st, err
	}
	defer rows.Close()

	tmp := dst + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return st, err
	}
	defer os.Remove(tmp)
	defer out.Close()

	bw := bufio.NewWriterSize(out, 1<<20)
	w := csv.NewWriter(bw)
	d := newDigest()
	for rows.Next() {
		cols, err := rows.Columns()
		if err != nil {
			return st, fmt.Errorf("row %d: %w", st.rows+1, err)
		}
		st.widest = max(st.widest, len(cols))
		// excelize trims trailing blanks; pad so every line has the same column count
		for len(cols) < st.width {
			cols = append(cols, "")
		}
		if err := w.Write(cols); err != nil {
			return st, err
		}
		d.record(cols)
		st.rows++
	}
	if err := rows.Error(); err != nil {
		return st, err
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return st, err
	}
	if err := bw.Flush(); err != nil {
		return st, err
	}
	if err := out.Close(); err != nil {
		return st, err
	}
	st.nonEmpty, st.sum = d.nonEmpty, d.sum()
	return st, os.Rename(tmp, dst)
}

// sheetWidth reads the declared used range (e.g. "A1:FZ77") to get the column count.
func sheetWidth(f *excelize.File, sheet string) int {
	dim, err := f.GetSheetDimension(sheet)
	if err != nil {
		return 0
	}
	_, last, ok := strings.Cut(dim, ":")
	if !ok {
		return 0
	}
	col, _, err := excelize.CellNameToCoordinates(last)
	if err != nil {
		return 0
	}
	return col
}

func moveFile(src, dst string) error {
	err := os.Rename(src, dst)
	if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Remove(src)
}
