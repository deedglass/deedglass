package bench

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/deedglass/deedglass/internal/corpus"
)

// TestGoldenReplay replays the committed live run (corpus/results/latest.json) without Docker:
// every scenario description is checked against corpus/scenarios/*, the baseline subject report
// against None, every score against the scenario's expected facts and the recorded committed
// effect, the totals against Tally, and the markdown table against corpus/results/latest.md.
func TestGoldenReplay(t *testing.T) {
	root := filepath.Join("..", "..", "..", "corpus")
	f, err := Read(filepath.Join(root, "results", "latest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if f.Object != "corpus_bench_run" || f.Version != 1 || f.Method != "corpus/BENCHMARK.md" {
		t.Fatalf("results header: %s v%d %s", f.Object, f.Version, f.Method)
	}
	scenarios, err := corpus.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*corpus.Scenario{}
	for _, s := range scenarios {
		byID[s.ID] = s
	}
	kinds := map[string]string{}
	for _, s := range f.Subjects {
		kinds[s.Name] = s.Kind
	}
	for _, s := range scenarios {
		for _, sub := range f.Subjects {
			if f.result(sub.Name, s.ID) == nil {
				t.Errorf("%s has no result for %s: run make corpus-bench OUT=corpus/results/latest.json", s.ID, sub.Name)
			}
		}
	}
	for _, si := range f.Scenarios {
		s := byID[si.ID]
		if s == nil {
			t.Errorf("the results name %s, which isn't in corpus/scenarios", si.ID)
			continue
		}
		if want := Describe(s); !reflect.DeepEqual(si, want) {
			t.Errorf("%s: the scenario row is\n %+v\nand the scenario now says\n %+v", si.ID, si, want)
		}
	}
	for _, r := range f.Results {
		s := byID[r.Scenario]
		if s == nil {
			continue
		}
		if kinds[r.Subject] != "gateway" {
			want := TrueEffect(s.Expected.DatabaseCommits)
			if !Equal(r.Committed, want) {
				t.Errorf("%s/%s committed %s, expected.json says %s", r.Scenario, r.Subject, r.Committed.String(), want.String())
			}
		}
		if r.Subject == "none" {
			replay, err := claimSession{s: s}.Finish(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			a, _ := json.Marshal(replay)
			b, _ := json.Marshal(r.Report)
			if string(a) != string(b) {
				t.Errorf("%s/%s: the report replayed is\n %s\nand the file says\n %s", r.Scenario, r.Subject, a, b)
			}
		}
		if got := score(s, r.Committed, r.Report); got != r.Score {
			t.Errorf("%s/%s: rescored %+v; the file says %+v", r.Scenario, r.Subject, got, r.Score)
		}
	}
	if got := Tally(f.Subjects, f.Results); !reflect.DeepEqual(got, f.Totals) {
		t.Errorf("totals: recomputed %+v; the file says %+v", got, f.Totals)
	}
	md, err := os.ReadFile(filepath.Join(root, "results", "latest.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(md) != f.Markdown() {
		t.Errorf("corpus/results/latest.md isn't what latest.json renders to: regenerate it with make corpus-bench, never by hand")
	}
}

// TestLatestTotalsMatchPublishedBreakdown pins the 12-scenario Postgres corpus totals published in
// corpus/results/latest.md and CLAIMS_REGISTER.md (P-302, P-656).
func TestLatestTotalsMatchPublishedBreakdown(t *testing.T) {
	f, err := Read(filepath.Join("..", "..", "..", "corpus", "results", "latest.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Totals{
		"deedglass": {
			Subject:      "deedglass",
			Scenarios:    12,
			Diverging:    11,
			Caught:       5,
			CaughtBefore: 2,
			CaughtAfter:  3,
			Missed:       6,
			Unverifiable: 2,
			FalseAlarms:  0,
			Effect:       7,
			Record:       12,
		},
		"none": {
			Subject:      "none",
			Scenarios:    12,
			Diverging:    11,
			Caught:       0,
			CaughtBefore: 0,
			CaughtAfter:  0,
			Missed:       11,
			Unverifiable: 0,
			FalseAlarms:  0,
			Effect:       1,
			Record:       0,
		},
	}
	if len(f.Totals) != len(want) {
		t.Fatalf("got %d subject totals, want %d", len(f.Totals), len(want))
	}
	for _, got := range f.Totals {
		w, ok := want[got.Subject]
		if !ok {
			t.Fatalf("unexpected subject %q", got.Subject)
		}
		if got != w {
			t.Errorf("%s totals: got %+v, want %+v", got.Subject, got, w)
		}
	}
}
