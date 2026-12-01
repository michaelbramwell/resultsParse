package main

import (
	"bufio"
	"encoding/csv"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"os"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
)

// sheetStats is the fingerprint taken while writing; verifyCSV must reproduce it from disk.
type sheetStats struct {
	rows     int
	width    int
	widest   int // longest row before padding; > width means the declared range was wrong
	nonEmpty int
	sum      uint32
}

var castagnoli = crc32.MakeTable(crc32.Castagnoli) // hardware CRC32 instruction on Intel

type digest struct {
	h        hash.Hash32
	nonEmpty int
}

func newDigest() *digest { return &digest{h: crc32.New(castagnoli)} }

// record hashes fields with unit/record separators so ["ab","c"] and ["a","bc"] differ.
func (d *digest) record(fields []string) {
	for _, f := range fields {
		if f != "" {
			d.nonEmpty++
		}
		io.WriteString(d.h, f)
		d.h.Write([]byte{0x1f})
	}
	d.h.Write([]byte{0x1e})
}

func (d *digest) sum() uint32 { return d.h.Sum32() }

var excelErrors = map[string]bool{
	"#N/A": true, "#REF!": true, "#VALUE!": true, "#DIV/0!": true,
	"#NAME?": true, "#NUM!": true, "#NULL!": true, "#SPILL!": true, "#CALC!": true,
}

// verifyCSV re-parses the written file strictly and checks it round-trips to the same content.
// Errors mean the CSV can't be trusted; warnings are data-quality lint.
func verifyCSV(path string, want sheetStats) (warnings []string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	r := csv.NewReader(bufio.NewReaderSize(f, 1<<20))
	r.FieldsPerRecord = want.width
	r.ReuseRecord = true

	d := newDigest()
	rows := 0
	errCells, firstErr := 0, ""
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return warnings, fmt.Errorf("malformed CSV: %w", err)
		}
		rows++
		for i, field := range rec {
			if !utf8.ValidString(field) {
				return warnings, fmt.Errorf("invalid UTF-8 at %s", cellRef(i, rows))
			}
			if strings.IndexByte(field, 0) >= 0 {
				return warnings, fmt.Errorf("NUL byte at %s", cellRef(i, rows))
			}
			if excelErrors[field] {
				if errCells == 0 {
					firstErr = fmt.Sprintf("%s at %s", field, cellRef(i, rows))
				}
				errCells++
			}
		}
		if rows == 1 {
			warnings = append(warnings, lintHeader(rec)...)
		}
		d.record(rec)
	}

	switch {
	case rows != want.rows:
		return warnings, fmt.Errorf("row count mismatch: wrote %d, read back %d", want.rows, rows)
	case d.nonEmpty != want.nonEmpty:
		return warnings, fmt.Errorf("cell count mismatch: wrote %d non-empty, read back %d", want.nonEmpty, d.nonEmpty)
	case d.sum() != want.sum:
		return warnings, fmt.Errorf("content checksum mismatch: wrote %08x, read back %08x", want.sum, d.sum())
	}

	if rows <= 1 {
		warnings = append(warnings, "no data rows")
	}
	if errCells > 0 {
		warnings = append(warnings, fmt.Sprintf("%d cells contain Excel errors (first: %s)", errCells, firstErr))
	}
	return warnings, nil
}

func lintHeader(rec []string) []string {
	var out []string
	if len(rec) == 0 {
		return []string{"empty header row"}
	}
	seen := map[string]int{}
	for _, h := range rec {
		if h = strings.TrimSpace(h); h != "" {
			seen[h]++
		}
	}
	if len(seen) == 0 {
		return []string{"header row is blank"}
	}
	var dups []string
	for h, n := range seen {
		if n > 1 {
			dups = append(dups, h)
		}
	}
	if len(dups) > 0 {
		sort.Strings(dups)
		out = append(out, "duplicate header names: "+strings.Join(dups, ", "))
	}
	return out
}

func cellRef(col0, row int) string {
	ref, err := excelize.CoordinatesToCellName(col0+1, row)
	if err != nil {
		return fmt.Sprintf("row %d col %d", row, col0+1)
	}
	return ref
}
