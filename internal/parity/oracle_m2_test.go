package parity

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/viridarius/treesitter/internal/tree"
)

type oracleResult struct {
	CaseID     string `json:"caseId"`
	InputSha   string `json:"inputSha256"`
	Status     string `json:"status"`
	Sexp       string `json:"sexp"`
	SexpSha256 string `json:"sexpSha256"`
	NodeCount  int    `json:"nodeCount"`
	HasError   bool   `json:"hasError"`
}

type oracleEnvelope struct {
	Results []oracleResult `json:"results"`
}

type parseCompareCase struct {
	CaseID      string `json:"caseId"`
	CStatus     string `json:"cStatus"`
	OwnStatus   string `json:"ownStatus"`
	SexpEqual   bool   `json:"sexpEqual"`
	SexpSha256  string `json:"sexpSha256"`
	CSexpSha256 string `json:"cSexpSha256"`
	NodeCount   int    `json:"nodeCount"`
	CNodeCount  int    `json:"cNodeCount"`
	HasError    bool   `json:"hasError"`
	CHasError   bool   `json:"cHasError"`
}

type parseCompareFile struct {
	Total         int                `json:"total"`
	SexpEqual     int                `json:"sexpEqual"`
	NodeCountEq   int                `json:"nodeCountEqual"`
	HasErrorEqual int                `json:"hasErrorEqual"`
	Cases         []parseCompareCase `json:"cases"`
}

type nodesCompareRow struct {
	CaseID    string `json:"caseId"`
	CRows     int    `json:"cRows"`
	OwnRows   int    `json:"ownRows"`
	CSha256   string `json:"cSha256"`
	OwnSha256 string `json:"ownSha256"`
	Equal     bool   `json:"equal"`
}

type nodesCompareFile struct {
	FileIdentical bool              `json:"fileIdentical"`
	CFileSha256   string            `json:"cFileSha256"`
	OwnFileSha256 string            `json:"ownFileSha256"`
	TotalRows     int               `json:"totalRows"`
	Cases         int               `json:"cases"`
	EqualCases    int               `json:"equalCases"`
	UnequalCases  int               `json:"unequalCases"`
	Rows          []nodesCompareRow `json:"rows"`
}

func loadOptionalJSON(t *testing.T, ev string, hasEv bool, rel string, v any) bool {
	t.Helper()
	data, ok := evidenceFile(t, ev, hasEv, rel)
	if !ok {
		return false
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("decode %s: %v", rel, err)
	}
	return true
}

// hashNodeTableCase returns the row count and SHA-256 of the exact JSONL lines
// of one case, matching the S1 nodehash comparison convention.
func hashNodeTableCase(tr *tree.Tree, caseID string) (int, string, error) {
	h := sha256.New()
	n, err := writeNodeTable(tr, caseID, h)
	if err != nil {
		return n, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// firstDiffSnippet summarizes where two long strings differ without dumping
// the entire S-expression into a test failure.
func firstDiffSnippet(want, got string) string {
	pos := 0
	for pos < len(want) && pos < len(got) && want[pos] == got[pos] {
		pos++
	}
	endW := pos + 80
	if endW > len(want) {
		endW = len(want)
	}
	endG := pos + 80
	if endG > len(got) {
		endG = len(got)
	}
	return fmt.Sprintf("first diff at %d (want len %d, got len %d)\n want: %q\n  got: %q",
		pos, len(want), len(got), want[pos:endW], got[pos:endG])
}

//nolint:gocognit // sequential oracle assertions over the pinned S1 evidence.
func TestM2OracleParseInputs(t *testing.T) {
	corpus := spikeCorpusRoot(t)
	mf := loadManifest(t, corpus)
	entries := goParseEntries(mf)
	if len(entries) != m2ParseInputsExpectedCases {
		t.Fatalf("manifest Go parse inputs = %d, want %d", len(entries), m2ParseInputsExpectedCases)
	}
	l := parityGrammar(t)

	ev, hasEv := spikeEvidenceRoot(t)
	var cOracle oracleEnvelope
	hasCOracle := loadOptionalJSON(t, ev, hasEv, "spike/results/own-m2/c-go-parse.json", &cOracle)
	cByID := make(map[string]oracleResult, len(cOracle.Results))
	for _, r := range cOracle.Results {
		cByID[r.CaseID] = r
	}
	var pc parseCompareFile
	hasPC := loadOptionalJSON(t, ev, hasEv, "agents/own-slice-m2/parse-compare.json", &pc)
	pcByID := make(map[string]parseCompareCase, len(pc.Cases))
	for _, r := range pc.Cases {
		pcByID[r.CaseID] = r
	}
	var nc nodesCompareFile
	hasNC := loadOptionalJSON(t, ev, hasEv, "agents/own-slice-m2/nodes-parse-compare.json", &nc)
	ncByID := make(map[string]nodesCompareRow, len(nc.Rows))
	for _, r := range nc.Rows {
		ncByID[r.CaseID] = r
	}

	whole := sha256.New()
	var byteCount int64
	rowsTotal := 0
	sexpEqualC, sawC := 0, 0
	sexpEqualPC, sawPC := 0, 0
	nodeEqualNC, sawNC := 0, 0
	detEqual := 0

	for _, e := range entries {
		data := readCorpusFixture(t, corpus, e.Path)
		if got := sha256HexBytes(data); got != e.SHA256 {
			t.Fatalf("input sha256 mismatch for %s: manifest %s file %s", e.ID, e.SHA256, got)
		}

		// First parse: S-expression + node table streamed into the whole-file hash.
		tr1 := parseFreshInternal(t, l, data)
		sexp1 := tr1.Sexp()
		hasErr1 := tr1.HasError()
		caseHash := sha256.New()
		w := NewNodeTableJSONLWriter(io.MultiWriter(whole, caseHash, countingWriter{n: &byteCount}))
		n1, werr := WalkNodeTable(tr1, e.ID, w.WriteRow)
		if werr != nil {
			tr1.Release()
			t.Fatalf("node-table walk %s: %v", e.ID, werr)
		}
		if ferr := w.Flush(); ferr != nil {
			tr1.Release()
			t.Fatalf("node-table flush %s: %v", e.ID, ferr)
		}
		tr1.Release()
		caseSha := hex.EncodeToString(caseHash.Sum(nil))
		sexpSha := sha256HexString(sexp1)

		// Second parse: determinism of S-expression and node-table bytes.
		tr2 := parseFreshInternal(t, l, data)
		sexp2 := tr2.Sexp()
		hasErr2 := tr2.HasError()
		n2, caseSha2, err := hashNodeTableCase(tr2, e.ID)
		tr2.Release()
		if err != nil {
			t.Fatalf("second node-table walk %s: %v", e.ID, err)
		}
		if sexp1 == sexp2 && hasErr1 == hasErr2 && n1 == n2 && caseSha == caseSha2 {
			detEqual++
		} else {
			t.Errorf("non-deterministic parse %s: sexp=%v hasError=%v rows=%d/%d nodeSha=%v",
				e.ID, sexp1 == sexp2, hasErr1 == hasErr2, n1, n2, caseSha == caseSha2)
		}
		rowsTotal += n1

		if c, ok := cByID[e.ID]; ok {
			sawC++
			if c.Status == "ok" && c.Sexp == sexp1 && c.SexpSha256 == sexpSha &&
				c.NodeCount == n1 && c.HasError == hasErr1 {
				sexpEqualC++
			} else {
				t.Errorf("C oracle mismatch %s: status %q/%q sexpEqual=%v sha %s/%s rows %d/%d hasError %v/%v\n%s",
					e.ID, c.Status, "ok", c.Sexp == sexp1, c.SexpSha256, sexpSha,
					c.NodeCount, n1, c.HasError, hasErr1, firstDiffSnippet(sexp1, c.Sexp))
			}
		}
		if row, ok := pcByID[e.ID]; ok {
			sawPC++
			if row.CStatus == "ok" && row.OwnStatus == "ok" && row.SexpEqual &&
				row.CSexpSha256 == sexpSha && row.SexpSha256 == sexpSha &&
				row.NodeCount == n1 && row.CNodeCount == n1 &&
				row.HasError == hasErr1 && row.CHasError == hasErr1 {
				sexpEqualPC++
			} else {
				t.Errorf("parse-compare evidence mismatch %s: %+v (ours sha=%s rows=%d hasError=%v)",
					e.ID, row, sexpSha, n1, hasErr1)
			}
		}
		if row, ok := ncByID[e.ID]; ok {
			sawNC++
			if row.Equal && row.CRows == n1 && row.OwnRows == n1 &&
				row.CSha256 == caseSha && row.OwnSha256 == caseSha {
				nodeEqualNC++
			} else {
				t.Errorf("nodes-parse-compare evidence mismatch %s: %+v (ours rows=%d sha=%s)",
					e.ID, row, n1, caseSha)
			}
		}
	}

	wholeSha := hex.EncodeToString(whole.Sum(nil))
	if rowsTotal != m2ParseInputsExpectedRows {
		t.Errorf("node-table rows = %d, want %d", rowsTotal, m2ParseInputsExpectedRows)
	}
	if wholeSha != m2ParseInputsExpectedSHA256 {
		t.Errorf("node-table JSONL sha256 = %s, want %s", wholeSha, m2ParseInputsExpectedSHA256)
	}
	if detEqual != len(entries) {
		t.Errorf("deterministic parses = %d/%d", detEqual, len(entries))
	}

	if hasPC {
		if sawPC != len(entries) || sexpEqualPC != len(entries) {
			t.Errorf("parse-compare evidence: saw %d, equal %d, want %d", sawPC, sexpEqualPC, len(entries))
		}
		if pc.Total != len(entries) {
			t.Errorf("parse-compare evidence total = %d, want %d", pc.Total, len(entries))
		}
	}
	if hasNC {
		if sawNC != len(entries) || nodeEqualNC != len(entries) {
			t.Errorf("nodes-parse-compare evidence: saw %d, equal %d, want %d", sawNC, nodeEqualNC, len(entries))
		}
		if !nc.FileIdentical || nc.TotalRows != m2ParseInputsExpectedRows ||
			nc.EqualCases != len(entries) || nc.UnequalCases != 0 ||
			nc.CFileSha256 != wholeSha || nc.OwnFileSha256 != wholeSha {
			t.Errorf("nodes-parse-compare file summary mismatch: %+v (whole %s)", nc, wholeSha)
		}
	}
	cDumpIdentical := false
	if hasCOracle {
		if len(cOracle.Results) != len(entries) || sawC != len(entries) || sexpEqualC != len(entries) {
			t.Errorf("C oracle parse results: results=%d saw=%d equal=%d want=%d",
				len(cOracle.Results), sawC, sexpEqualC, len(entries))
		}
		cDumpIdentical = compareCParseDump(t, ev, wholeSha, byteCount)
	} else {
		t.Logf("C oracle parse results unavailable; pinned hashes and recorded evidence only")
	}

	t.Logf("PARITY-M2-PARSE: cases=%d sexpEqualC=%d sexpEqualEvidence=%d nodeEqualEvidence=%d rows=%d jsonlSha256=%s bytes=%d deterministic=%d/%d cDumpIdentical=%v hasEvidence=%v",
		len(entries), sexpEqualC, sexpEqualPC, nodeEqualNC, rowsTotal, wholeSha, byteCount,
		detEqual, len(entries), cDumpIdentical, hasEv)
}

// compareCParseDump compares the produced whole-JSONL hash and byte count with
// the C oracle dump file when it is present.
func compareCParseDump(t *testing.T, ev, wholeSha string, byteCount int64) bool {
	t.Helper()
	dumpPath := filepath.Join(ev, "spike", "results", "own-m2", "c-go-parse.nodes.jsonl")
	if _, err := os.Stat(dumpPath); err != nil {
		t.Logf("C oracle node-table dump not present at %s; whole-JSONL sha compared with evidence hashes", dumpPath)
		return false
	}
	dumpSha, dumpSize := fileSHA256(t, dumpPath)
	if dumpSha != wholeSha || dumpSize != byteCount {
		t.Errorf("C oracle node-table dump mismatch: sha %s/%s size %d/%d",
			dumpSha, wholeSha, dumpSize, byteCount)
		return false
	}
	return true
}

//nolint:gocognit // sequential oracle assertions over the pinned S1 evidence.
func TestM2OracleCorpusTests(t *testing.T) {
	corpus := spikeCorpusRoot(t)
	mf := loadManifest(t, corpus)
	runs := goCorpusRuns(mf)
	if len(runs) != m2CorpusExpectedRuns {
		t.Fatalf("manifest Go corpus-test runs = %d, want %d", len(runs), m2CorpusExpectedRuns)
	}
	l := parityGrammar(t)

	ev, hasEv := spikeEvidenceRoot(t)
	var cOracle oracleEnvelope
	hasCOracle := loadOptionalJSON(t, ev, hasEv, "spike/results/own-m2/c-go-corpus.json", &cOracle)
	cByID := make(map[string]oracleResult, len(cOracle.Results))
	for _, r := range cOracle.Results {
		cByID[r.CaseID] = r
	}

	whole := sha256.New()
	var byteCount int64
	rowsTotal := 0
	oursByCase := make(map[string]int, len(runs))
	oursShaByCase := make(map[string]string, len(runs))
	passCount, failCount := 0, 0
	byRule := map[string]int{}
	sexpEqualC := 0
	for i := range runs {
		run := runs[i]
		ct := run.unit
		data := readCorpusFixture(t, corpus, ct.InputPath)
		if got := sha256HexBytes(data); got != ct.InputSha256 {
			t.Fatalf("corpus input sha mismatch %s: manifest %s file %s", run.caseID, ct.InputSha256, got)
		}
		tr := parseFreshInternal(t, l, data)
		sexp := tr.Sexp()
		hasErr := tr.HasError()
		caseHash := sha256.New()
		w := NewNodeTableJSONLWriter(io.MultiWriter(whole, caseHash, countingWriter{n: &byteCount}))
		n, werr := WalkNodeTable(tr, run.caseID, w.WriteRow)
		if werr != nil {
			tr.Release()
			t.Fatalf("node-table walk %s: %v", run.caseID, werr)
		}
		if ferr := w.Flush(); ferr != nil {
			tr.Release()
			t.Fatalf("node-table flush %s: %v", run.caseID, ferr)
		}
		tr.Release()
		rowsTotal += n
		oursByCase[run.caseID] = n
		oursShaByCase[run.caseID] = hex.EncodeToString(caseHash.Sum(nil))

		rule, pass := corpusConformance(ct, sexp, hasErr)
		byRule[rule]++
		if pass {
			passCount++
		} else {
			failCount++
			t.Errorf("corpus conformance failed %s (rule %s): expected %q\n%s",
				run.caseID, rule, ct.ExpectedSexp, firstDiffSnippet(sexp, ct.ExpectedSexp))
		}
		if c, ok := cByID[run.caseID]; ok {
			if c.Status == "ok" && c.Sexp == sexp && c.SexpSha256 == sha256HexString(sexp) &&
				c.NodeCount == n && c.HasError == hasErr {
				sexpEqualC++
			} else {
				t.Errorf("C corpus oracle mismatch %s: status %q/%q sexpEqual=%v rows %d/%d hasError %v/%v sha %s/%s",
					run.caseID, c.Status, "ok", c.Sexp == sexp, c.NodeCount, n,
					c.HasError, hasErr, c.SexpSha256, sha256HexString(sexp))
			}
		}
	}

	wholeSha := hex.EncodeToString(whole.Sum(nil))
	if rowsTotal != m2CorpusExpectedRows {
		t.Errorf("corpus node-table rows = %d, want %d", rowsTotal, m2CorpusExpectedRows)
	}
	if wholeSha != m2CorpusExpectedSHA256 {
		t.Errorf("corpus node-table JSONL sha256 = %s, want %s", wholeSha, m2CorpusExpectedSHA256)
	}
	if failCount != 0 || passCount != len(runs) {
		t.Errorf("corpus conformance pass=%d fail=%d, want %d/0", passCount, failCount, len(runs))
	}
	if byRule["sexp-fields"] != 7 || byRule["sexp-stripped"] != 60 || byRule["error-has-error"] != 0 {
		t.Errorf("corpus conformance rules = %v, want sexp-fields=7 sexp-stripped=60 error-has-error=0", byRule)
	}

	joinEqual := 0
	cDumpIdentical := false
	if hasCOracle {
		if len(cOracle.Results) != len(runs) || sexpEqualC != len(runs) {
			t.Errorf("C corpus results: results=%d sexpEqual=%d want=%d", len(cOracle.Results), sexpEqualC, len(runs))
		}
		joinEqual, cDumpIdentical = joinCorpusOracle(t, ev, hasEv, runs, oursByCase, oursShaByCase, wholeSha)
	} else {
		t.Logf("C corpus oracle results unavailable; pinned hashes and conformance only")
	}

	t.Logf("PARITY-M2-CORPUS: runs=%d conformancePass=%d conformanceFail=%d byRule=%v rows=%d jsonlSha256=%s bytes=%d cSexpEqual=%d/%d cDumpIdentical=%v join=%d/%d",
		len(runs), passCount, failCount, byRule, rowsTotal, wholeSha, byteCount,
		sexpEqualC, len(runs), cDumpIdentical, joinEqual, len(runs))
}

// joinCorpusOracle compares our per-case node-table rows and line hashes with
// the C corpus dump (or the recorded nodes-corpus-compare evidence when the
// dump is absent), returning the join count and whether the whole dump matched.
func joinCorpusOracle(
	t *testing.T,
	ev string,
	hasEv bool,
	runs []corpusRun,
	oursByCase map[string]int,
	oursShaByCase map[string]string,
	wholeSha string,
) (int, bool) {
	t.Helper()
	dumpPath := filepath.Join(ev, "spike", "results", "own-m2", "c-go-corpus.nodes.jsonl")
	data, ok := readOptionalFile(t, dumpPath)
	if !ok {
		return compareWithNodesCompareEvidence(t, ev, hasEv, "agents/own-slice-m2/nodes-corpus-compare.json", oursByCase, oursShaByCase), false
	}
	cRows, cShas, cSha, cRowsTotal, err := hashNodeJSONLByCase(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("parse C corpus node dump: %v", err)
	}
	dumpIdentical := cSha == wholeSha && cRowsTotal == m2CorpusExpectedRows && len(cRows) == len(runs)
	if !dumpIdentical {
		t.Errorf("C corpus node-table dump mismatch: sha %s/%s rows %d/%d cases %d/%d",
			cSha, wholeSha, cRowsTotal, m2CorpusExpectedRows, len(cRows), len(runs))
	}
	join := 0
	for i := range runs {
		run := runs[i]
		cShaCase, cOk := cShas[run.caseID]
		cRow, rOk := cRows[run.caseID]
		if cOk && rOk && cRow == oursByCase[run.caseID] && cShaCase == oursShaByCase[run.caseID] {
			join++
		} else {
			t.Errorf("corpus join mismatch %s: C rows=%d sha=%s, ours rows=%d sha=%s (found %v/%v)",
				run.caseID, cRow, cShaCase, oursByCase[run.caseID], oursShaByCase[run.caseID], rOk, cOk)
		}
	}
	return join, dumpIdentical
}

func corpusConformance(ct *corpusTest, sexp string, hasErr bool) (string, bool) {
	expected := ct.ExpectedSexp
	hasFields := strings.Contains(expected, ": (")
	rule := "sexp-stripped"
	switch {
	case ct.Markers.Error:
		rule = "error-has-error"
	case hasFields:
		rule = "sexp-fields"
	}
	if rule == "error-has-error" {
		return rule, hasErr
	}
	if rule == "sexp-fields" {
		return rule, sexp == expected
	}
	return rule, stripSexpFields(sexp) == expected
}

// hashNodeJSONLByCase groups a node-table JSONL stream by caseId, returning
// the row count and line SHA-256 per case, the whole-stream SHA-256 and total
// rows.
func hashNodeJSONLByCase(r io.Reader) (map[string]int, map[string]string, string, int, error) {
	type caseState struct {
		h hash.Hash
		n int
	}
	rows := map[string]int{}
	states := map[string]*caseState{}
	whole := sha256.New()
	total := 0
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		line := append([]byte(nil), sc.Bytes()...)
		whole.Write(line)
		whole.Write([]byte("\n"))
		var m struct {
			CaseID string `json:"caseId"`
		}
		if err := json.Unmarshal(line, &m); err != nil {
			return nil, nil, "", 0, err
		}
		st := states[m.CaseID]
		if st == nil {
			st = &caseState{h: sha256.New()}
			states[m.CaseID] = st
		}
		st.h.Write(line)
		st.h.Write([]byte("\n"))
		st.n++
		rows[m.CaseID] = st.n
		total++
	}
	if err := sc.Err(); err != nil {
		return nil, nil, "", 0, err
	}
	hashes := make(map[string]string, len(states))
	for id, st := range states {
		hashes[id] = hex.EncodeToString(st.h.Sum(nil))
	}
	return rows, hashes, hex.EncodeToString(whole.Sum(nil)), total, nil
}

func compareWithNodesCompareEvidence(t *testing.T, ev string, hasEv bool, rel string, rows map[string]int, shas map[string]string) int {
	t.Helper()
	var nc nodesCompareFile
	if !loadOptionalJSON(t, ev, hasEv, rel, &nc) {
		return 0
	}
	equal := 0
	for _, r := range nc.Rows {
		if r.Equal && rows[r.CaseID] == r.CRows && rows[r.CaseID] == r.OwnRows &&
			shas[r.CaseID] == r.CSha256 && shas[r.CaseID] == r.OwnSha256 {
			equal++
		} else {
			t.Errorf("corpus nodes evidence mismatch %s: %+v (ours rows=%d sha=%s)",
				r.CaseID, r, rows[r.CaseID], shas[r.CaseID])
		}
	}
	return equal
}

type glrEvidenceRow struct {
	CaseID           string `json:"caseId"`
	CStatus          string `json:"cStatus"`
	OwnStatus        string `json:"ownStatus"`
	SexpEqual        bool   `json:"sexpEqual"`
	NodeTableEqual   bool   `json:"nodeTableEqual"`
	NodeTableLineEq  bool   `json:"nodeTableLineEqual"`
	CNodeRows        int    `json:"cNodeRows"`
	OwnNodeRows      int    `json:"ownNodeRows"`
	CNodeTableSha    string `json:"cNodeTableSha256"`
	OwnNodeTableSha  string `json:"ownNodeTableSha256"`
	Forks            int    `json:"forks"`
	ForksAdvance     int    `json:"forksAdvance"`
	ForksReduce      int    `json:"forksReduce"`
	DPSelects        int    `json:"dpSelects"`
	DPTreeSelects    int    `json:"dpTreeSelects"`
	DPVersionSelects int    `json:"dpVersionSelects"`
	DPReduceActions  int    `json:"dpReduceActions"`
}

func glrPinnedRowCount(caseID string) (int, bool) {
	counts := map[string]int{
		"go/glr/glr-01-conversion-vs-call.go":               57,
		"go/glr/glr-02-generic-call.go":                     55,
		"go/glr/glr-03-qualified-type.go":                   66,
		"go/glr/glr-04-generic-type.go":                     54,
		"go/glr/glr-05-parameter-declaration.go":            82,
		"go/glr/glr-06-type-parameter-constraint.go":        31,
		"go/glr/glr-07-type-parameter-any.go":               30,
		"go/glr/glr-08-type-parameter-nested-generic.go":    32,
		"go/glr/glr-09-dynamic-precedence-map-type.go":      129,
		"go/glr/glr-10-dynamic-precedence-index-generic.go": 75,
		"go/glr/glr-11-dynamic-precedence-conversion.go":    71,
	}
	n, ok := counts[caseID]
	return n, ok
}

//nolint:gocognit // sequential oracle assertions over the pinned S1 evidence.
func TestM2OracleGLR(t *testing.T) {
	corpus := spikeCorpusRoot(t)
	mf := loadManifest(t, corpus)
	var entries []manifestEntry
	for _, e := range goParseEntries(mf) {
		if strings.HasPrefix(e.ID, "go/glr/") {
			entries = append(entries, e)
		}
	}
	if len(entries) != 11 {
		t.Fatalf("manifest Go GLR entries = %d, want 11", len(entries))
	}
	l := parityGrammar(t)

	ev, hasEv := spikeEvidenceRoot(t)
	var glrRows []glrEvidenceRow
	hasGLR := loadOptionalJSON(t, ev, hasEv, "agents/own-slice-m2/glr-evidence.json", &glrRows)
	glrByID := make(map[string]glrEvidenceRow, len(glrRows))
	for _, r := range glrRows {
		glrByID[r.CaseID] = r
	}
	var pc parseCompareFile
	hasPC := loadOptionalJSON(t, ev, hasEv, "agents/own-slice-m2/parse-compare.json", &pc)
	pcByID := make(map[string]parseCompareCase, len(pc.Cases))
	for _, r := range pc.Cases {
		pcByID[r.CaseID] = r
	}
	var cOracle oracleEnvelope
	hasCOracle := loadOptionalJSON(t, ev, hasEv, "spike/results/own-m2/c-go-parse.json", &cOracle)
	cByID := make(map[string]oracleResult, len(cOracle.Results))
	for _, r := range cOracle.Results {
		cByID[r.CaseID] = r
	}

	sexpEqual, nodeEqual, firingObserved := 0, 0, 0
	for _, e := range entries {
		data := readCorpusFixture(t, corpus, e.Path)
		if got := sha256HexBytes(data); got != e.SHA256 {
			t.Fatalf("input sha256 mismatch for %s: manifest %s file %s", e.ID, e.SHA256, got)
		}
		tr := parseFreshInternal(t, l, data)
		sexp := tr.Sexp()
		hasErr := tr.HasError()
		n, caseSha, err := hashNodeTableCase(tr, e.ID)
		tr.Release()
		if err != nil {
			t.Fatalf("node-table walk %s: %v", e.ID, err)
		}
		wantRows, ok := glrPinnedRowCount(e.ID)
		if !ok {
			t.Fatalf("no pinned row count for %s", e.ID)
		}
		if n != wantRows {
			t.Errorf("GLR %s rows = %d, want %d", e.ID, n, wantRows)
		}

		row, hasRow := glrByID[e.ID]
		evOK, firingOK := applyGLREvidence(t, hasGLR, e.ID, row, hasRow, n, caseSha, wantRows)
		if evOK {
			sexpEqual++
			nodeEqual++
		}
		if firingOK {
			firingObserved++
		}
		if hasPC {
			pr, ok := pcByID[e.ID]
			if !ok {
				t.Errorf("parse-compare lacks GLR case %s", e.ID)
			} else if pr.CStatus != "ok" || pr.OwnStatus != "ok" || !pr.SexpEqual ||
				pr.SexpSha256 != sha256HexString(sexp) || pr.CSexpSha256 != sha256HexString(sexp) ||
				pr.NodeCount != n || pr.CNodeCount != n || pr.HasError != hasErr || pr.CHasError != hasErr {
				t.Errorf("GLR parse-compare mismatch %s: %+v (ours sha=%s rows=%d hasError=%v)",
					e.ID, pr, sha256HexString(sexp), n, hasErr)
			}
		}
		if hasCOracle {
			c, ok := cByID[e.ID]
			if !ok {
				t.Errorf("C oracle parse results lack GLR case %s", e.ID)
			} else if c.Status != "ok" || c.Sexp != sexp || c.SexpSha256 != sha256HexString(sexp) ||
				c.NodeCount != n || c.HasError != hasErr {
				t.Errorf("GLR C oracle mismatch %s: status %q sexpEqual=%v rows %d/%d hasError %v/%v",
					e.ID, c.Status, c.Sexp == sexp, c.NodeCount, n, c.HasError, hasErr)
			}
		}
	}
	if hasGLR {
		if len(glrRows) != len(entries) {
			t.Errorf("glr-evidence rows = %d, want %d", len(glrRows), len(entries))
		}
		if sexpEqual != len(entries) || nodeEqual != len(entries) || firingObserved != len(entries) {
			t.Errorf("GLR evidence summary: sexpEqual=%d nodeTableEqual=%d firingObserved=%d want=%d",
				sexpEqual, nodeEqual, firingObserved, len(entries))
		}
	}
	t.Logf("PARITY-GLR: cases=%d sexpEqual=%d nodeTableEqual=%d firingObserved=%d hasEvidence=%v hasCOracle=%v",
		len(entries), sexpEqual, nodeEqual, firingObserved, hasGLR, hasCOracle)
}

func applyGLREvidence(t *testing.T, hasEvidence bool, caseID string, row glrEvidenceRow, hasRow bool, n int, caseSha string, wantRows int) (evOK, firingOK bool) {
	t.Helper()
	if !hasEvidence {
		return false, false
	}
	if !hasRow {
		t.Errorf("glr-evidence lacks case %s", caseID)
		return false, false
	}
	return checkGLREvidence(t, caseID, row, n, caseSha, wantRows)
}

// checkGLREvidence verifies one recorded GLR evidence row against our result
// (equality and row count) and the recorded C firing counter consistency.
func checkGLREvidence(t *testing.T, caseID string, row glrEvidenceRow, n int, caseSha string, wantRows int) (evOK, firingOK bool) {
	t.Helper()
	evOK = row.CStatus == "ok" && row.OwnStatus == "ok" && row.SexpEqual && row.NodeTableEqual &&
		row.NodeTableLineEq && row.CNodeRows == n && row.OwnNodeRows == n &&
		row.CNodeTableSha == caseSha && row.OwnNodeTableSha == caseSha && row.CNodeRows == wantRows
	if !evOK {
		t.Errorf("GLR evidence mismatch %s: %+v (ours rows=%d sha=%s)", caseID, row, n, caseSha)
	}
	isDP := strings.Contains(caseID, "dynamic-precedence")
	switch {
	case isDP:
		firingOK = row.DPSelects > 0 && row.DPSelects == row.DPTreeSelects+row.DPVersionSelects
		if !firingOK {
			t.Errorf("GLR dynamic-precedence firing not recorded for %s: dpSelects=%d tree=%d version=%d",
				caseID, row.DPSelects, row.DPTreeSelects, row.DPVersionSelects)
		}
	default:
		firingOK = row.Forks > 0 && row.Forks == row.ForksAdvance+row.ForksReduce
		if !firingOK {
			t.Errorf("GLR conflict firing not recorded for %s: forks=%d advance=%d reduce=%d",
				caseID, row.Forks, row.ForksAdvance, row.ForksReduce)
		}
	}
	return evOK, firingOK
}
