package main

import (
	"encoding/csv"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestSlugify(t *testing.T) {
	cases := map[string]string{
		"Report Fremantle Running Festival 2026 - 1 - Half v1": "report-fremantle-running-festival-2026-1-half-v1",
		"  Café & Résumé (Final)!! ":                           "cafe-resume-final",
		"日本語":                                                  "",
	}
	for in, want := range cases {
		if got := slugify(in); got != want {
			t.Errorf("slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIsCandidate(t *testing.T) {
	for path, want := range map[string]bool{
		"a.xlsx": true, "B.XLSX": true, "c.xls": true, "~$lock.xlsx": false, ".hidden.xlsx": false, "d.csv": false,
	} {
		if got := isCandidate(path); got != want {
			t.Errorf("isCandidate(%q) = %v", path, got)
		}
	}
}

func copySample(t *testing.T, name, dir string) string {
	t.Helper()
	in, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	dst := filepath.Join(dir, filepath.Base(name))
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestConvertSampleAndDetectTampering(t *testing.T) {
	drop := t.TempDir()
	// synthetic fixture; its "A1" declared range also exercises the rewrite-at-real-width path
	src := copySample(t, "testdata/Report Sample Running Festival 2026 - 4 - Half Relay v1.xlsx", drop)
	out := filepath.Join(drop, "converted")

	res := convertFile(src, out, false)
	if res.err != nil {
		t.Fatalf("convert: %v", res.err)
	}
	if !regexp.MustCompile(`^report-sample-running-festival-2026-4-half-relay-v1-\d{8}-\d{6}$`).MatchString(filepath.Base(res.outDir)) {
		t.Errorf("unexpected folder name %q", filepath.Base(res.outDir))
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Errorf("original should have been moved out of the drop folder")
	}
	if _, err := os.Stat(filepath.Join(res.outDir, filepath.Base(src))); err != nil {
		t.Errorf("original not archived: %v", err)
	}

	csvPath := filepath.Join(res.outDir, "report-sample-running-festival-2026-4-half-relay-v1.csv")
	data, err := os.ReadFile(csvPath)
	if err != nil {
		t.Fatal(err)
	}
	if res.rows < 1 {
		t.Fatalf("expected data rows, got %d", res.rows)
	}

	recs := readCSV(t, csvPath)
	for i, r := range recs {
		if len(r) != 182 {
			t.Fatalf("line %d has %d fields, want 182", i+1, len(r))
		}
	}
	for _, want := range []string{`Smith, Jones & "Co"`, "Zoë", "Line one\nLine two"} {
		if !hasField(recs, want) {
			t.Errorf("edge-case value %q did not round-trip", want)
		}
	}

	// re-derive the fingerprint, then corrupt one byte and make sure verify notices
	st := fingerprint(t, csvPath)
	if _, err := verifyCSV(csvPath, st); err != nil {
		t.Fatalf("clean file failed verification: %v", err)
	}
	i := strings.Index(string(data), "\n") + 1
	data[i] ^= 0x01
	if err := os.WriteFile(csvPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyCSV(csvPath, st); err == nil {
		t.Fatal("tampered CSV passed verification")
	}
}

func TestFailedConversionIsQuarantined(t *testing.T) {
	drop := t.TempDir()
	src := filepath.Join(drop, "Broken Results.xlsx")
	if err := os.WriteFile(src, []byte("not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := convertFile(src, filepath.Join(drop, "converted"), false)
	if res.err == nil {
		t.Fatal("expected failure")
	}
	if !strings.HasSuffix(res.outDir, "-failed") {
		t.Errorf("failed folder not marked: %s", res.outDir)
	}
	if _, err := os.Stat(filepath.Join(res.outDir, "errors.txt")); err != nil {
		t.Errorf("errors.txt missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(res.outDir, "Broken Results.xlsx")); err != nil {
		t.Errorf("original not moved into failed folder: %v", err)
	}
}

func readCSV(t *testing.T, path string) [][]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	recs, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

func hasField(recs [][]string, want string) bool {
	for _, r := range recs {
		for _, v := range r {
			if v == want {
				return true
			}
		}
	}
	return false
}

func fingerprint(t *testing.T, path string) sheetStats {
	t.Helper()
	recs := readCSV(t, path)
	d := newDigest()
	for _, r := range recs {
		d.record(r)
	}
	return sheetStats{rows: len(recs), width: len(recs[0]), nonEmpty: d.nonEmpty, sum: d.sum()}
}

func TestRevealPaths(t *testing.T) {
	ok := result{outDir: "/o/a", csvs: []string{"/o/a/a.csv"}}
	bad := result{outDir: "/o/b-failed", err: os.ErrInvalid}
	cases := []struct {
		in   []result
		want []string
	}{
		{[]result{ok}, []string{"/o/a/a.csv"}},
		{[]result{bad}, []string{"/o/b-failed/errors.txt"}},
		{[]result{{err: os.ErrInvalid}}, nil},
		{[]result{ok, bad}, []string{"/o/a", "/o/b-failed"}},
	}
	for _, c := range cases {
		if got := revealPaths(c.in, nil); strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("revealPaths = %v, want %v", got, c.want)
		}
	}
}
