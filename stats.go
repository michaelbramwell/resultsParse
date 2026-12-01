package main

import (
	"bufio"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// "Report Fremantle Running Festival 2026 - 1 - Half v1" → festival, event number, event label.
var eventNameRe = regexp.MustCompile(`^(.+?)\s+-\s+(\d+)\s+-\s+(.+?)(?:\s+v\d+)?$`)

type eventID struct {
	festival string // display title, e.g. "Fremantle Running Festival 2026"
	num      int
	label    string
}

// parseEventName falls back to treating the whole name as a one-event festival.
func parseEventName(base string) eventID {
	m := eventNameRe.FindStringSubmatch(base)
	if m == nil {
		return eventID{festival: base, num: 1, label: base}
	}
	n, _ := strconv.Atoi(m[2])
	title := m[1]
	if t, ok := strings.CutPrefix(title, "Report "); ok {
		title = t
	}
	return eventID{festival: title, num: n, label: m[3]}
}

const (
	female = iota
	male
	unknownGender
	nGenders
)

var genderNames = [nGenders]string{"Female", "Male", "Unknown"}

var ageBands = []string{"Under 16", "16-19", "20-29", "30-39", "40-49", "50-59", "60-69", "70+"}

func ageBand(age int) int {
	switch {
	case age < 16:
		return 0
	case age < 20:
		return 1
	case age >= 70:
		return len(ageBands) - 1
	default:
		return age / 10 // 20s → band 2 … 60s → band 6
	}
}

// eventStats counts finishers only. Relay teams add their member count to runners but
// carry no per-member age or gender, so demographics cover solo finishers.
type eventStats struct {
	id          eventID
	name        string // from the Event column
	runners     int
	teams       int
	relayRunner int
	gender      [nGenders]int
	bands       []int
	genderBands [nGenders][]int
	ages        []int
	noAge       int

	// timing system's own totals ("12/1692" → 1692), kept to reconcile against
	posTotals    map[int]bool
	rawGender    map[string]int // keyed by the file's own label so "Unknown"/"Mixed" stay separate
	genderTotals map[string]map[int]bool
}

func newEventStats(id eventID) eventStats {
	s := eventStats{id: id, name: id.label, bands: make([]int, len(ageBands)),
		posTotals: map[int]bool{}, rawGender: map[string]int{}, genderTotals: map[string]map[int]bool{}}
	for g := range s.genderBands {
		s.genderBands[g] = make([]int, len(ageBands))
	}
	return s
}

func (s *eventStats) solo() int { return s.runners - s.relayRunner }

var teamOfRe = regexp.MustCompile(`(?i)^team of (\d+)$`)

func computeEventStats(csvPath string, id eventID) (eventStats, error) {
	s := newEventStats(id)
	f, err := os.Open(csvPath)
	if err != nil {
		return s, err
	}
	defer f.Close()
	r := csv.NewReader(bufio.NewReaderSize(f, 1<<20))
	r.ReuseRecord = true

	header, err := r.Read()
	if err != nil {
		return s, fmt.Errorf("read header: %w", err)
	}
	col := map[string]int{}
	for i, h := range header {
		col[strings.TrimSpace(h)] = i
	}
	statusCol, ok := col["Finish Status"]
	if !ok {
		return s, errors.New(`no "Finish Status" column; not a results file?`)
	}
	get := func(rec []string, name string) string {
		if i, ok := col[name]; ok && i < len(rec) {
			return strings.TrimSpace(rec[i])
		}
		return ""
	}

	named := false
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return s, err
		}
		if !strings.EqualFold(strings.TrimSpace(rec[statusCol]), "Finished") {
			continue
		}
		if ev := get(rec, "Event"); ev != "" && !named {
			s.name, named = ev, true
		}
		if d, ok := denominator(get(rec, "Pos/Count")); ok {
			s.posTotals[d] = true
		}
		if m := teamOfRe.FindStringSubmatch(get(rec, "Category")); m != nil {
			n, _ := strconv.Atoi(m[1])
			s.teams++
			s.runners += n
			s.relayRunner += n
			continue
		}
		s.runners++
		raw := strings.ToLower(get(rec, "Gender"))
		s.rawGender[raw]++
		if d, ok := denominator(get(rec, "Gender Pos/Count")); ok {
			if s.genderTotals[raw] == nil {
				s.genderTotals[raw] = map[int]bool{}
			}
			s.genderTotals[raw][d] = true
		}
		g := unknownGender
		switch raw {
		case "female", "f":
			g = female
		case "male", "m":
			g = male
		}
		s.gender[g]++
		// 0 or blank means no usable date of birth
		age, err := strconv.Atoi(get(rec, "Age"))
		if err != nil || age < 1 || age > 100 {
			s.noAge++
			continue
		}
		b := ageBand(age)
		s.ages = append(s.ages, age)
		s.bands[b]++
		s.genderBands[g][b]++
	}
	sort.Ints(s.ages)
	return s, s.check()
}

func denominator(posCount string) (int, bool) {
	_, d, ok := strings.Cut(posCount, "/")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(d))
	return n, err == nil
}

// reconcile compares our counts with the timing system's own totals. Relay teams are ranked as teams.
// checked is false when the file carries no Pos/Count data to compare with.
func (s *eventStats) reconcile() (checked bool, problems []string) {
	if rows := s.solo() + s.teams; len(s.posTotals) > 0 {
		checked = true
		if len(s.posTotals) != 1 || !s.posTotals[rows] {
			problems = append(problems, fmt.Sprintf("%s: %d finishers, timing system total %v", s.name, rows, sortedKeys(s.posTotals)))
		}
	}
	labels := make([]string, 0, len(s.genderTotals))
	for l := range s.genderTotals {
		labels = append(labels, l)
	}
	sort.Strings(labels)
	for _, l := range labels {
		checked = true
		if t := s.genderTotals[l]; len(t) != 1 || !t[s.rawGender[l]] {
			problems = append(problems, fmt.Sprintf("%s: %d %q finishers, timing system total %v", s.name, s.rawGender[l], l, sortedKeys(t)))
		}
	}
	return checked, problems
}

func (s *eventStats) timingStatus() string {
	checked, problems := s.reconcile()
	switch {
	case !checked:
		return "not available"
	case len(problems) > 0:
		return "mismatch"
	}
	return "match"
}

func sortedKeys(m map[int]bool) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

// check asserts every breakdown adds back up to the finisher counts.
func (s *eventStats) check() error {
	solo := s.solo()
	if sum(s.gender[:]) != solo {
		return fmt.Errorf("gender total %d != solo finishers %d", sum(s.gender[:]), solo)
	}
	if sum(s.bands)+s.noAge != solo {
		return fmt.Errorf("age bands %d + no age %d != solo finishers %d", sum(s.bands), s.noAge, solo)
	}
	if len(s.ages) != sum(s.bands) {
		return fmt.Errorf("aged finishers %d != age band total %d", len(s.ages), sum(s.bands))
	}
	gb := 0
	for g := range s.genderBands {
		gb += sum(s.genderBands[g])
	}
	if gb != sum(s.bands) {
		return fmt.Errorf("gender-by-age total %d != age band total %d", gb, sum(s.bands))
	}
	return nil
}

// merge folds events into one festival-wide total.
func merge(events []eventStats) eventStats {
	t := newEventStats(eventID{label: "All events"})
	t.name = "All events"
	for _, e := range events {
		t.runners += e.runners
		t.teams += e.teams
		t.relayRunner += e.relayRunner
		t.noAge += e.noAge
		t.ages = append(t.ages, e.ages...)
		for g := range t.gender {
			t.gender[g] += e.gender[g]
			for b := range ageBands {
				t.genderBands[g][b] += e.genderBands[g][b]
			}
		}
		for b := range ageBands {
			t.bands[b] += e.bands[b]
		}
	}
	sort.Ints(t.ages)
	return t
}

func (s *eventStats) meanAge() (float64, bool) {
	if len(s.ages) == 0 {
		return 0, false
	}
	return float64(sum(s.ages)) / float64(len(s.ages)), true
}

func (s *eventStats) medianAge() (float64, bool) {
	n := len(s.ages)
	if n == 0 {
		return 0, false
	}
	if n%2 == 1 {
		return float64(s.ages[n/2]), true
	}
	return float64(s.ages[n/2-1]+s.ages[n/2]) / 2, true
}

func sum(xs []int) int {
	t := 0
	for _, x := range xs {
		t += x
	}
	return t
}

func pct(n, of int) string {
	if of == 0 {
		return ""
	}
	return strconv.FormatFloat(100*float64(n)/float64(of), 'f', 1, 64)
}

// writeStatsCSV writes tidy rows (event, metric, group, value, percent) for each event given.
func writeStatsCSV(path string, events ...eventStats) error {
	tmp := path + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	defer f.Close()
	w := csv.NewWriter(f)
	w.Write([]string{"event", "metric", "group", "value", "percent"})
	for _, e := range events {
		row := func(metric, group string, v any, p string) {
			w.Write([]string{e.name, metric, group, fmt.Sprint(v), p})
		}
		row("finishers", "runners", e.runners, "")
		if e.teams > 0 {
			row("finishers", "relay teams", e.teams, "")
			row("finishers", "relay runners (no age/gender recorded)", e.relayRunner, "")
		}
		solo := e.solo()
		for g, n := range e.gender {
			row("gender", genderNames[g], n, pct(n, solo))
		}
		aged := len(e.ages)
		for b, n := range e.bands {
			row("age_band", ageBands[b], n, pct(n, aged))
		}
		row("age_band", "Not recorded", e.noAge, "")
		for g := range e.genderBands {
			for b, n := range e.genderBands[g] {
				row("gender_by_age", genderNames[g]+" "+ageBands[b], n, pct(n, aged))
			}
		}
		if m, ok := e.meanAge(); ok {
			row("age", "average", strconv.FormatFloat(m, 'f', 1, 64), "")
		}
		if m, ok := e.medianAge(); ok {
			row("age", "median", strconv.FormatFloat(m, 'f', 1, 64), "")
		}
		if e.id.label != "All events" {
			row("timing_check", "finisher and gender totals vs timing system", e.timingStatus(), "")
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
