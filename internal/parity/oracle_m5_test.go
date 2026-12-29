package parity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	ts "github.com/viridarius/treesitter"
	"github.com/viridarius/treesitter/internal/parse"
)

type robustnessExpectation struct {
	caseID     string
	kind       string
	status     string
	sexpSha    string
	nodeCount  int
	hasError   bool
	cStatus    string
	cNodeCount int
	cHasError  bool
	shapeEqual bool
}

func parseRobustnessTSV(t *testing.T, data []byte) map[string]robustnessExpectation {
	t.Helper()
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) < 2 {
		t.Fatal("robustness-analysis.tsv has no rows")
	}
	out := make(map[string]robustnessExpectation, len(lines)-1)
	for i, line := range lines[1:] {
		if strings.HasPrefix(line, "SUMMARY") || strings.HasPrefix(line, "DIFFS:") ||
			strings.HasPrefix(line, "CLASS-GATE:") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 12 {
			t.Fatalf("robustness-analysis.tsv line %d: %d columns, want 12", i+2, len(cols))
		}
		nodeCount, err := strconv.Atoi(cols[4])
		if err != nil {
			t.Fatalf("line %d nodeCount: %v", i+2, err)
		}
		hasError, err := strconv.ParseBool(cols[5])
		if err != nil {
			t.Fatalf("line %d hasError: %v", i+2, err)
		}
		cNodeCount, err := strconv.Atoi(cols[9])
		if err != nil {
			t.Fatalf("line %d cNodeCount: %v", i+2, err)
		}
		cHasError, err := strconv.ParseBool(cols[10])
		if err != nil {
			t.Fatalf("line %d cHasError: %v", i+2, err)
		}
		shapeEqual, err := strconv.ParseBool(cols[11])
		if err != nil {
			t.Fatalf("line %d shapeEqual: %v", i+2, err)
		}
		exp := robustnessExpectation{
			caseID:     cols[0],
			kind:       cols[1],
			status:     cols[2],
			sexpSha:    cols[3],
			nodeCount:  nodeCount,
			hasError:   hasError,
			cStatus:    cols[8],
			cNodeCount: cNodeCount,
			cHasError:  cHasError,
			shapeEqual: shapeEqual,
		}
		if _, dup := out[exp.caseID]; dup {
			t.Fatalf("duplicate robustness case %s", exp.caseID)
		}
		out[exp.caseID] = exp
	}
	return out
}

func goRobustnessEntries(mf *manifest) []manifestEntry {
	var out []manifestEntry
	for _, e := range mf.Entries {
		if e.Language != "go" {
			continue
		}
		switch e.Kind {
		case "invalid", "robustness", "utf8", "realworld":
			out = append(out, e)
		}
	}
	return out
}

// parsePublicClassified parses through the public facade with the default S5
// caps and a 60 s watchdog, mapping the outcome to the protocol S5 classes.
func parsePublicClassified(l *ts.Language, data []byte) (tr *ts.Tree, class, msg string) {
	defer func() {
		if r := recover(); r != nil {
			tr = nil
			class = "crash"
			msg = fmt.Sprintf("panic: %v", r)
		}
	}()
	p, err := ts.NewParser(l)
	if err != nil {
		return nil, "error", err.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	tree, err := p.Parse(ctx, data)
	if err != nil {
		switch {
		case errors.Is(err, ts.ErrWorkLimit), errors.Is(err, ts.ErrNodeLimit):
			return nil, "step-limit", err.Error()
		case errors.Is(err, context.DeadlineExceeded):
			return nil, "timeout", err.Error()
		default:
			return nil, "bounded-parse-error", err.Error()
		}
	}
	return tree, "ok", ""
}

//nolint:gocognit // sequential oracle assertions over the pinned S1 evidence.
func TestM5Robustness(t *testing.T) {
	corpus := spikeCorpusRoot(t)
	mf := loadManifest(t, corpus)
	entries := goRobustnessEntries(mf)
	if len(entries) != 31 {
		t.Fatalf("manifest Go robustness cases = %d, want 31", len(entries))
	}

	ev, hasEv := spikeEvidenceRoot(t)
	tsvData, ok := evidenceFile(t, ev, hasEv, "agents/own-slice-m5/robustness-analysis.tsv")
	if !ok {
		t.Skip("private M5 robustness evidence unavailable: agents/own-slice-m5/robustness-analysis.tsv")
	}
	expect := parseRobustnessTSV(t, tsvData)
	if len(expect) != 31 {
		t.Fatalf("robustness-analysis.tsv rows = %d, want 31", len(expect))
	}
	if caseData, ok := evidenceFile(t, ev, hasEv, "agents/own-slice-m5/robustness-cases.txt"); ok {
		listed := strings.Split(strings.TrimSpace(string(caseData)), ",")
		if len(listed) != len(entries) {
			t.Errorf("robustness-cases.txt lists %d cases, want %d", len(listed), len(entries))
		}
		for i, id := range listed {
			id = strings.TrimSpace(id)
			if i < len(entries) && id != entries[i].ID {
				t.Errorf("robustness-cases.txt[%d] = %q, manifest order has %q", i, id, entries[i].ID)
			}
		}
	}

	grammarBlob, err := os.ReadFile(filepath.Join(moduleRoot(t), "testdata", "grammar", "go.tsgrammar"))
	if err != nil {
		t.Fatalf("read go.tsgrammar: %v", err)
	}
	lang, err := ts.LoadLanguage(grammarBlob)
	if err != nil {
		t.Fatalf("LoadLanguage: %v", err)
	}

	classAgree, shapeEqual, okCount := 0, 0, 0
	var bounded []string
	for _, e := range entries {
		data := readCorpusFixture(t, corpus, e.Path)
		if got := sha256HexBytes(data); got != e.SHA256 {
			t.Fatalf("input sha256 mismatch for %s: manifest %s file %s", e.ID, e.SHA256, got)
		}
		limits := parse.DefaultLimits(len(data))
		wantWork := parse.WorkCapBase + parse.WorkCapPerByte*uint64(len(data))
		wantNodes := parse.NodeCapBase + parse.NodeCapPerByte*uint64(len(data))
		if limits.MaxWorkOps != wantWork || limits.MaxNodes != wantNodes {
			t.Fatalf("case %s default caps = %+v, want work=%d nodes=%d", e.ID, limits, wantWork, wantNodes)
		}
		exp, hasExp := expect[e.ID]
		if !hasExp {
			t.Errorf("robustness-analysis.tsv lacks case %s", e.ID)
			continue
		}
		start := time.Now()
		tr, class, msg := parsePublicClassified(lang, data)
		elapsed := time.Since(start)
		if class == exp.status && exp.status == exp.cStatus {
			classAgree++
		} else {
			t.Errorf("case %s class mismatch: ours=%q expected=%q cStatus=%q msg=%q",
				e.ID, class, exp.status, exp.cStatus, msg)
		}
		switch class {
		case "ok":
			okCount++
			root := tr.RootNode()
			sexp, serr := root.SExpr(lang)
			if serr != nil {
				tr.Release()
				t.Fatalf("case %s: Node.SExpr: %v", e.ID, serr)
			}
			hasErr := root.HasError()
			count := int(root.DescendantCount())
			tr.Release()
			sha := sha256HexString(sexp)
			if sha == exp.sexpSha && count == exp.nodeCount && hasErr == exp.hasError &&
				exp.cNodeCount == exp.nodeCount && exp.cHasError == exp.hasError && exp.shapeEqual {
				shapeEqual++
			} else {
				t.Errorf("case %s shape mismatch: sha %s/%s rows %d/%d hasError %v/%v cRows=%d cHasError=%v shapeEqual=%v",
					e.ID, sha, exp.sexpSha, count, exp.nodeCount, hasErr, exp.hasError,
					exp.cNodeCount, exp.cHasError, exp.shapeEqual)
			}
			t.Logf("M5 case=%s kind=%s class=%s nodeCount=%d hasError=%v sexpSha=%s elapsed=%s",
				e.ID, exp.kind, class, count, hasErr, sha, elapsed.Round(time.Millisecond))
		default:
			bounded = append(bounded, fmt.Sprintf("%s:%s:%s", e.ID, class, msg))
			if tr != nil {
				tr.Release()
			}
			t.Logf("M5 case=%s kind=%s class=%s error=%s elapsed=%s",
				e.ID, exp.kind, class, msg, elapsed.Round(time.Millisecond))
		}
	}
	if classAgree != len(entries) {
		t.Errorf("class agreement = %d/%d, want %d/%d", classAgree, len(entries), len(entries), len(entries))
	}
	if okCount != len(entries) || len(bounded) != 0 {
		t.Errorf("ok=%d bounded-errors=%d, want %d/0 (%v)", okCount, len(bounded), len(entries), bounded)
	}
	if shapeEqual != len(entries) {
		t.Errorf("shape equal = %d/%d, want %d/%d", shapeEqual, len(entries), len(entries), len(entries))
	}
	t.Logf("PARITY-M5: selected=%d ok=%d classAgree=%d/%d shapeEqual=%d/%d boundedErrors=%d",
		len(entries), okCount, classAgree, len(entries), shapeEqual, len(entries), len(bounded))
}
