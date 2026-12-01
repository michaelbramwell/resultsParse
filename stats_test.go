package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseEventName(t *testing.T) {
	cases := map[string]eventID{
		"Report Fremantle Running Festival 2026 - 1 - Half v1":        {"Fremantle Running Festival 2026", 1, "Half"},
		"Report Fremantle Running Festival 2026 - 4 - Half Relay v12": {"Fremantle Running Festival 2026", 4, "Half Relay"},
		"City Fun Run - 2 - 5km":                                      {"City Fun Run", 2, "5km"},
		"loose results":                                               {"loose results", 1, "loose results"},
	}
	for in, want := range cases {
		if got := parseEventName(in); got != want {
			t.Errorf("parseEventName(%q) = %+v, want %+v", in, got, want)
		}
	}
}

func TestAgeBand(t *testing.T) {
	for age, want := range map[int]string{1: "Under 16", 15: "Under 16", 16: "16-19", 19: "16-19", 20: "20-29", 29: "20-29", 69: "60-69", 70: "70+", 100: "70+"} {
		if got := ageBands[ageBand(age)]; got != want {
			t.Errorf("ageBand(%d) = %s, want %s", age, got, want)
		}
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// 4 solo + 2 relay teams finished: Pos/Count totals 6; gender totals per the file's own labels
const sampleResults = `Event,Finish Status,Gender,Age,Category,Pos/Count,Gender Pos/Count
Fun Run,Finished,Female,34,30-34,1/6,1/1
Fun Run,Finished,Male,15,Under 16,2/6,1/2
Fun Run,Finished,male,71,70-74,3/6,2/2
Fun Run,Finished,Unknown,0,,4/6,1/1
Fun Run,Pre-race withdrawal,Female,40,40-44,,
Fun Run,Unofficial finisher,Female,40,40-44,,
Fun Run,Finished,Mixed,21,Team of 3,5/6,1/2
Fun Run,Finished,Mixed,21,team of 2,6/6,2/2
Fun Run,Withdrawn during race,Mixed,21,Team of 3,,
`

func TestComputeEventStats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.csv")
	writeFile(t, path, sampleResults)
	s, err := computeEventStats(path, eventID{festival: "F", num: 1, label: "Fun"})
	if err != nil {
		t.Fatal(err)
	}
	checks := map[string][2]int{
		"runners (4 solo + 3 + 2 relay)": {s.runners, 9},
		"teams":                          {s.teams, 2},
		"relay runners":                  {s.relayRunner, 5},
		"female":                         {s.gender[female], 1},
		"male (case-insensitive)":        {s.gender[male], 2},
		"unknown":                        {s.gender[unknownGender], 1},
		"no usable age":                  {s.noAge, 1},
		"under 16":                       {s.bands[0], 1},
		"70+":                            {s.bands[len(ageBands)-1], 1},
	}
	for name, c := range checks {
		if c[0] != c[1] {
			t.Errorf("%s = %d, want %d", name, c[0], c[1])
		}
	}
	if m, _ := s.meanAge(); m != 40 {
		t.Errorf("mean age = %v, want 40", m)
	}
	if m, _ := s.medianAge(); m != 34 {
		t.Errorf("median age = %v, want 34", m)
	}
	if checked, problems := s.reconcile(); !checked || len(problems) > 0 {
		t.Errorf("reconcile = %v %v, want checked with no problems", checked, problems)
	}
}

func TestReconcileFlagsTimingMismatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.csv")
	// timing system ranked 3 finishers and 2 females; the file only has 2 finished rows, 1 female
	writeFile(t, path, "Event,Finish Status,Gender,Pos/Count,Gender Pos/Count\nRun,Finished,Female,1/3,1/2\nRun,Finished,Male,2/3,1/1\n")
	s, err := computeEventStats(path, eventID{label: "Run"})
	if err != nil {
		t.Fatal(err)
	}
	checked, problems := s.reconcile()
	if !checked || len(problems) != 2 {
		t.Fatalf("want 2 problems (total and female), got checked=%v %v", checked, problems)
	}
	if s.timingStatus() != "mismatch" {
		t.Errorf("timingStatus = %q", s.timingStatus())
	}
}

func TestReconcileWithoutTimingColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.csv")
	writeFile(t, path, "Event,Finish Status,Gender\nRun,Finished,Female\n")
	s, err := computeEventStats(path, eventID{label: "Run"})
	if err != nil {
		t.Fatal(err)
	}
	if s.timingStatus() != "not available" {
		t.Errorf("timingStatus = %q, want not available", s.timingStatus())
	}
}

func TestComputeEventStatsRejectsNonResults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.csv")
	writeFile(t, path, "Name,Score\na,1\n")
	if _, err := computeEventStats(path, eventID{}); err == nil {
		t.Fatal("expected error for a file without Finish Status")
	}
}

func TestFestivalReportUsesLatestPerEvent(t *testing.T) {
	out := t.TempDir()
	event := func(dir, src string, finishers int) {
		writeFile(t, filepath.Join(out, dir, src), "xlsx")
		body := "Event,Finish Status,Gender,Age\n" + strings.Repeat("Run,Finished,Female,30\n", finishers)
		writeFile(t, filepath.Join(out, dir, "e.csv"), body)
		writeFile(t, filepath.Join(out, dir, "e-stats.csv"), "ignored")
	}
	event("fest-1-half-v1-20261201-100000", "Report Fest - 1 - Half v1.xlsx", 5)
	event("fest-1-half-v2-20261201-110000", "Report Fest - 1 - Half v2.xlsx", 7) // corrected re-drop wins
	event("fest-2-10k-v1-20261201-100000", "Report Fest - 2 - 10k v1.xlsx", 3)
	event("fest-2-10k-v1-20261201-120000-failed", "Report Fest - 2 - 10k v1.xlsx", 100)
	event("other-1-x-v1-20261201-100000", "Report Other - 1 - X v1.xlsx", 50)

	pdf, _, err := buildFestivalReport(out, "Fest")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(pdf)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkPDF(b); err != nil {
		t.Fatal(err)
	}
	csv, err := os.ReadFile(filepath.Join(out, "fest-participation-report.csv"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(csv), "All events,finishers,runners,10,") {
		t.Errorf("festival total should be 7 + 3 = 10:\n%s", csv)
	}
}

func TestCheckPDFRejectsTruncated(t *testing.T) {
	if err := checkPDF([]byte("%PDF-1.3\n" + strings.Repeat("x", 2000))); err == nil {
		t.Fatal("PDF without EOF marker accepted")
	}
}
