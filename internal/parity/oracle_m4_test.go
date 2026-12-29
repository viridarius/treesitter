package parity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	ts "github.com/viridarius/treesitter"
	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/parse"
	"github.com/viridarius/treesitter/internal/text"
	"github.com/viridarius/treesitter/internal/tree"
)

type incBlock struct {
	ScriptID              string    `json:"scriptId"`
	Step                  int       `json:"step"`
	TotalSteps            int       `json:"totalSteps"`
	SetupStepsApplied     int       `json:"setupStepsApplied"`
	EditCount             int       `json:"editCount"`
	StartByte             uint32    `json:"startByte"`
	OldEndByte            uint32    `json:"oldEndByte"`
	NewEndByte            uint32    `json:"newEndByte"`
	StartPoint            pointJSON `json:"startPoint"`
	OldEndPoint           pointJSON `json:"oldEndPoint"`
	NewEndPoint           pointJSON `json:"newEndPoint"`
	InitialSha256         string    `json:"initialSha256"`
	ResultSha256          string    `json:"resultSha256"`
	IncrementalEqualsFull bool      `json:"incrementalEqualsFull"`
	FullSexpSha256        string    `json:"fullSexpSha256"`
	FullNodeCount         int       `json:"fullNodeCount"`
}

type incRecord struct {
	CaseID      string    `json:"caseId"`
	Status      string    `json:"status"`
	InputSha256 string    `json:"inputSha256"`
	SexpSha256  string    `json:"sexpSha256"`
	Sexp        string    `json:"sexp"`
	NodeCount   int       `json:"nodeCount"`
	HasError    bool      `json:"hasError"`
	Incremental *incBlock `json:"incremental"`
}

type incEnvelope struct {
	Incremental struct {
		IncludedTotal         int      `json:"includedTotal"`
		Selected              int      `json:"selected"`
		EqualToFull           int      `json:"equalToFull"`
		NotEqualToFull        int      `json:"notEqualToFull"`
		NotEqualToFullCaseIDs []string `json:"notEqualToFullCaseIds"`
		Errors                int      `json:"errors"`
	} `json:"incremental"`
	Summary struct {
		Selected int `json:"selected"`
		OK       int `json:"ok"`
		Error    int `json:"error"`
	} `json:"summary"`
	Results []incRecord `json:"results"`
}

type incStatsStep struct {
	CaseID                string `json:"caseId"`
	ScriptID              string `json:"scriptId"`
	Step                  int    `json:"step"`
	OldDigestBefore       string `json:"oldDigestBefore"`
	OldDigestAfterEdit    string `json:"oldDigestAfterEdit"`
	OldDigestAfterParse   string `json:"oldDigestAfterParse"`
	OldSnapshotImmutable  bool   `json:"oldSnapshotImmutable"`
	OldDigestEqualsFresh  bool   `json:"oldDigestEqualsFresh"`
	DigestIncEqualsFull   bool   `json:"digestIncEqualsFull"`
	EditVisited           int    `json:"editVisited"`
	EditNodesEdited       int    `json:"editNodesEdited"`
	EditNodesCloned       int    `json:"editNodesCloned"`
	ReusedNodes           int    `json:"reusedNodes"`
	BreakdownTopOfStack   int    `json:"breakdownTopOfStack"`
	BreakdownLookahead    int    `json:"breakdownLookahead"`
	LexedTokens           int    `json:"lexedTokens"`
	CachedTokenHits       int    `json:"cachedTokenHits"`
	SexpEqual             bool   `json:"sexpEqual"`
	NodeTableEqual        bool   `json:"nodeTableEqual"`
	NodeTableDigestInc    string `json:"nodeTableDigestInc"`
	NodeTableDigestFull   string `json:"nodeTableDigestFull"`
	FullNodeCount         int    `json:"fullNodeCount"`
	IncrementalEqualsFull bool   `json:"incrementalEqualsFull"`
}

type incStatsFile struct {
	Steps []incStatsStep `json:"steps"`
}

func toPublicEdit(se seqEdit) ts.InputEdit {
	return ts.InputEdit{
		StartByte:   se.StartByte,
		OldEndByte:  se.OldEndByte,
		NewEndByte:  se.NewEndByte,
		StartPoint:  ts.Point{Row: se.StartPoint.Row, Column: se.StartPoint.Column},
		OldEndPoint: ts.Point{Row: se.OldEndPoint.Row, Column: se.OldEndPoint.Column},
		NewEndPoint: ts.Point{Row: se.NewEndPoint.Row, Column: se.NewEndPoint.Column},
	}
}

func toInternalEdit(se seqEdit) tree.InputEdit {
	return tree.InputEdit{
		StartByte:   se.StartByte,
		OldEndByte:  se.OldEndByte,
		NewEndByte:  se.NewEndByte,
		StartPoint:  text.Point{Row: se.StartPoint.Row, Column: se.StartPoint.Column},
		OldEndPoint: text.Point{Row: se.OldEndPoint.Row, Column: se.OldEndPoint.Column},
		NewEndPoint: text.Point{Row: se.NewEndPoint.Row, Column: se.NewEndPoint.Column},
	}
}

func newPublicParser(t *testing.T, l *ts.Language) *ts.Parser {
	t.Helper()
	p, err := ts.NewParser(l)
	if err != nil {
		t.Fatalf("NewParser: %v", err)
	}
	return p
}

func parsePublicFresh(t *testing.T, l *ts.Language, data []byte) *ts.Tree {
	t.Helper()
	tr, err := newPublicParser(t, l).Parse(context.Background(), data)
	if err != nil {
		t.Fatalf("public Parse: %v", err)
	}
	return tr
}

func parsePublicIncremental(t *testing.T, l *ts.Language, data []byte, old *ts.Tree) *ts.Tree {
	t.Helper()
	tr, err := newPublicParser(t, l).ParseIncremental(context.Background(), data, old)
	if err != nil {
		t.Fatalf("public ParseIncremental: %v", err)
	}
	return tr
}

func publicTreeFacts(t *testing.T, l *ts.Language, tr *ts.Tree) (sexp string, hasErr bool, count int) {
	t.Helper()
	root := tr.RootNode()
	sexp, err := root.SExpr(l)
	if err != nil {
		t.Fatalf("Node.SExpr: %v", err)
	}
	return sexp, root.HasError(), int(root.DescendantCount())
}

func publicSexpHash(t *testing.T, l *ts.Language, tr *ts.Tree) string {
	t.Helper()
	root := tr.RootNode()
	sexp, err := root.SExpr(l)
	if err != nil {
		t.Fatalf("Node.SExpr (snapshot): %v", err)
	}
	return sha256HexString(sexp)
}

func parseInternalIncremental(t *testing.T, l *lang.Language, old *tree.Tree, data []byte, stats *parse.ParseStats) *tree.Tree {
	t.Helper()
	if stats == nil {
		stats = &parse.ParseStats{}
	}
	p := parse.New(l, nil)
	tr, err := p.ParseWithStats(context.Background(), paritySource(data), old, stats)
	if err != nil {
		t.Fatalf("internal incremental parse: %v", err)
	}
	return tr
}

type m4PublicOutcome struct {
	CaseID            string
	InputSha256       string
	Status            string
	SexpSha256        string
	Sexp              string
	NodeCount         int
	HasError          bool
	Incremental       incBlock
	OldSexpBefore     string
	OldSexpAfterEdit  string
	OldSexpAfterParse string
	EqualToFresh      bool
}

func validateIncludedStep(t *testing.T, inc manifestSliceInc, script *editScriptDoc, entry manifestEntry) *editScriptStep {
	t.Helper()
	if inc.Kind != "single" || inc.Edits != 1 {
		t.Fatalf("included step %s#%d is not single-edit (kind=%q edits=%d)", inc.ScriptID, inc.Step, inc.Kind, inc.Edits)
	}
	if script.ID != inc.ScriptID {
		t.Fatalf("edit script id %q != manifest scriptId %q", script.ID, inc.ScriptID)
	}
	if script.InitialSha256 != entry.SHA256 {
		t.Fatalf("edit script %s initial sha %s != manifest entry %s", inc.ScriptID, script.InitialSha256, entry.SHA256)
	}
	if inc.Step < 1 || inc.Step > len(script.Steps) {
		t.Fatalf("step %d out of range for %s (%d steps)", inc.Step, inc.ScriptID, len(script.Steps))
	}
	mstep := &script.Steps[inc.Step-1]
	if mstep.Index != inc.Step {
		t.Fatalf("step index mismatch: array[%d].index = %d", inc.Step-1, mstep.Index)
	}
	if len(mstep.Sequential) != 1 {
		t.Fatalf("step %d has %d sequential edits; included steps are single-edit", inc.Step, len(mstep.Sequential))
	}
	return mstep
}

// replayPublicSetup replays script steps 1..step-1 on the public API tree,
// exactly like the M4 harness setup replay (all steps, including deferred).
func replayPublicSetup(
	t *testing.T,
	l *ts.Language,
	script *editScriptDoc,
	upTo int,
	content []byte,
	cur *ts.Tree,
) ([]byte, *ts.Tree) {
	t.Helper()
	for j := 1; j < upTo; j++ {
		step := &script.Steps[j-1]
		if step.Index != j {
			t.Fatalf("setup step index mismatch: array[%d].index = %d", j-1, step.Index)
		}
		for k := range step.Sequential {
			se := step.Sequential[k]
			nt := applySeqEdit(content, se)
			if err := cur.Edit(toPublicEdit(se)); err != nil {
				t.Fatalf("setup step %d edit %d: %v", j, k, err)
			}
			ntree := parsePublicIncremental(t, l, nt, cur)
			cur.Release()
			content = nt
			cur = ntree
		}
		if step.ResultSha256 != "" {
			if got := sha256HexBytes(content); got != step.ResultSha256 {
				t.Fatalf("setup step %d result sha mismatch: script %s, applied %s", j, step.ResultSha256, got)
			}
		}
	}
	return content, cur
}

func runPublicStep(
	t *testing.T,
	l *ts.Language,
	corpus string,
	entry manifestEntry,
	script *editScriptDoc,
	inc manifestSliceInc,
	caseID string,
) m4PublicOutcome {
	t.Helper()
	mstep := validateIncludedStep(t, inc, script, entry)
	input := readCorpusFixture(t, corpus, entry.Path)
	if got := sha256HexBytes(input); got != entry.SHA256 {
		t.Fatalf("%s initial input sha mismatch: manifest %s file %s", caseID, entry.SHA256, got)
	}
	content := input
	oldTree := parsePublicFresh(t, l, content)
	content, oldTree = replayPublicSetup(t, l, script, inc.Step, content, oldTree)

	se := mstep.Sequential[0]
	newText := applySeqEdit(content, se)
	resultSha := sha256HexBytes(newText)
	if mstep.ResultSha256 == "" || resultSha != mstep.ResultSha256 {
		oldTree.Release()
		t.Fatalf("%s result sha mismatch: script %s, applied %s", caseID, mstep.ResultSha256, resultSha)
	}
	if mstep.ResultBytes != nil && int64(len(newText)) != *mstep.ResultBytes {
		oldTree.Release()
		t.Fatalf("%s result bytes %d != script %d", caseID, len(newText), *mstep.ResultBytes)
	}

	oldBefore := publicSexpHash(t, l, oldTree)
	cp := oldTree.Copy()
	if cp == nil {
		oldTree.Release()
		t.Fatalf("%s: Tree.Copy returned nil", caseID)
	}
	if err := cp.Edit(toPublicEdit(se)); err != nil {
		cp.Release()
		oldTree.Release()
		t.Fatalf("%s: Tree.Edit: %v", caseID, err)
	}
	oldAfterEdit := publicSexpHash(t, l, oldTree)
	incTree := parsePublicIncremental(t, l, newText, cp)
	oldAfterParse := publicSexpHash(t, l, oldTree)
	cp.Release()
	if oldBefore != oldAfterEdit || oldBefore != oldAfterParse {
		t.Errorf("%s: old snapshot changed: before=%s afterEdit=%s afterParse=%s",
			caseID, oldBefore, oldAfterEdit, oldAfterParse)
	}

	incSexp, incHasErr, incCount := publicTreeFacts(t, l, incTree)
	incTree.Release()
	fullTree := parsePublicFresh(t, l, newText)
	fullSexp, fullHasErr, fullCount := publicTreeFacts(t, l, fullTree)
	fullTree.Release()
	oldTree.Release()

	incSexpSha := sha256HexString(incSexp)
	fullSexpSha := sha256HexString(fullSexp)
	equalsFresh := incSexp == fullSexp && incCount == fullCount && incHasErr == fullHasErr

	block := incBlock{
		ScriptID:              inc.ScriptID,
		Step:                  inc.Step,
		TotalSteps:            len(script.Steps),
		SetupStepsApplied:     inc.Step - 1,
		EditCount:             len(mstep.Sequential),
		StartByte:             se.StartByte,
		OldEndByte:            se.OldEndByte,
		NewEndByte:            se.NewEndByte,
		StartPoint:            se.StartPoint,
		OldEndPoint:           se.OldEndPoint,
		NewEndPoint:           se.NewEndPoint,
		InitialSha256:         script.InitialSha256,
		ResultSha256:          resultSha,
		IncrementalEqualsFull: equalsFresh && fullSexpSha == incSexpSha && fullCount == incCount,
		FullSexpSha256:        fullSexpSha,
		FullNodeCount:         fullCount,
	}
	return m4PublicOutcome{
		CaseID:            caseID,
		InputSha256:       resultSha,
		Status:            "ok",
		SexpSha256:        incSexpSha,
		Sexp:              incSexp,
		NodeCount:         incCount,
		HasError:          incHasErr,
		Incremental:       block,
		OldSexpBefore:     oldBefore,
		OldSexpAfterEdit:  oldAfterEdit,
		OldSexpAfterParse: oldAfterParse,
		EqualToFresh:      equalsFresh,
	}
}

func runM4PublicScenario(t *testing.T, corpus string, mf *manifest, langData []byte) []m4PublicOutcome {
	t.Helper()
	pubLang, err := ts.LoadLanguage(langData)
	if err != nil {
		t.Fatalf("LoadLanguage: %v", err)
	}
	entries := goEntriesByID(mf)
	scripts := goScriptsByID(mf)
	docs := make(map[string]*editScriptDoc, len(scripts))
	out := make([]m4PublicOutcome, 0, len(mf.SliceIncremental.Included))
	for i := range mf.SliceIncremental.Included {
		inc := mf.SliceIncremental.Included[i]
		entry, ok := entries[inc.Target]
		if !ok {
			t.Fatalf("sliceIncremental target entry %q not found", inc.Target)
		}
		scriptEntry, ok := scripts[inc.ScriptID]
		if !ok {
			t.Fatalf("sliceIncremental script %q not found", inc.ScriptID)
		}
		doc := docs[inc.ScriptID]
		if doc == nil {
			doc = loadEditScript(t, corpus, scriptEntry.Path)
			docs[inc.ScriptID] = doc
		}
		caseID := fmt.Sprintf("%s#%d", inc.ScriptID, inc.Step)
		out = append(out, runPublicStep(t, pubLang, corpus, entry, doc, inc, caseID))
	}
	return out
}

func compareM4OutcomesWithOracle(t *testing.T, label string, outcomes []m4PublicOutcome, oracle *incEnvelope) int {
	t.Helper()
	byID := make(map[string]incRecord, len(oracle.Results))
	for _, r := range oracle.Results {
		if _, dup := byID[r.CaseID]; dup {
			t.Errorf("%s: duplicate caseId %s", label, r.CaseID)
		}
		byID[r.CaseID] = r
	}
	if len(oracle.Results) != len(outcomes) {
		t.Errorf("%s: results=%d, want %d", label, len(oracle.Results), len(outcomes))
	}
	matched := 0
	for i := range outcomes {
		o := &outcomes[i]
		c, ok := byID[o.CaseID]
		if !ok {
			t.Errorf("%s: missing case %s", label, o.CaseID)
			continue
		}
		blockOK := c.Incremental != nil && *c.Incremental == o.Incremental
		if c.Status == "ok" && o.Status == "ok" &&
			c.InputSha256 == o.InputSha256 &&
			c.SexpSha256 == o.SexpSha256 && c.Sexp == o.Sexp &&
			c.NodeCount == o.NodeCount && c.HasError == o.HasError &&
			blockOK && o.EqualToFresh && o.Incremental.IncrementalEqualsFull &&
			o.Incremental.FullSexpSha256 == o.SexpSha256 &&
			o.Incremental.FullNodeCount == o.NodeCount {
			matched++
		} else {
			t.Errorf("%s mismatch %s: status %q/%q inputSha=%v sexpSha=%v sexpEqual=%v rows %d/%d hasError %v/%v blockEqual=%v equalToFresh=%v incBlock=%+v oracleBlock=%+v",
				label, o.CaseID, c.Status, o.Status, c.InputSha256 == o.InputSha256,
				c.SexpSha256 == o.SexpSha256, c.Sexp == o.Sexp, c.NodeCount, o.NodeCount,
				c.HasError, o.HasError, blockOK, o.EqualToFresh, o.Incremental, c.Incremental)
		}
	}
	return matched
}

func m4OutcomeDigest(t *testing.T, outcomes []m4PublicOutcome) string {
	t.Helper()
	h := sha256.New()
	for i := range outcomes {
		o := &outcomes[i]
		if _, err := fmt.Fprintf(h, "%s|%s|%s|%s|%d|%t|%+v|%s|%s|%s|%t\n",
			o.CaseID, o.InputSha256, o.Status, o.SexpSha256, o.NodeCount, o.HasError,
			o.Incremental, o.OldSexpBefore, o.OldSexpAfterEdit, o.OldSexpAfterParse, o.EqualToFresh); err != nil {
			t.Fatalf("digest write: %v", err)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sameM4Outcomes(a, b []m4PublicOutcome) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].CaseID != b[i].CaseID || a[i].InputSha256 != b[i].InputSha256 ||
			a[i].Status != b[i].Status || a[i].SexpSha256 != b[i].SexpSha256 ||
			a[i].Sexp != b[i].Sexp || a[i].NodeCount != b[i].NodeCount ||
			a[i].HasError != b[i].HasError || a[i].Incremental != b[i].Incremental ||
			a[i].OldSexpBefore != b[i].OldSexpBefore ||
			a[i].OldSexpAfterEdit != b[i].OldSexpAfterEdit ||
			a[i].OldSexpAfterParse != b[i].OldSexpAfterParse ||
			a[i].EqualToFresh != b[i].EqualToFresh {
			return false
		}
	}
	return true
}

func TestM4IncrementalPublicAPI(t *testing.T) {
	corpus := spikeCorpusRoot(t)
	mf := loadManifest(t, corpus)
	if len(mf.SliceIncremental.Included) != 30 {
		t.Fatalf("manifest sliceIncremental.included = %d, want 30", len(mf.SliceIncremental.Included))
	}
	grammarBlob, err := os.ReadFile(filepath.Join(moduleRoot(t), "testdata", "grammar", "go.tsgrammar"))
	if err != nil {
		t.Fatalf("read go.tsgrammar: %v", err)
	}
	outcomes := runM4PublicScenario(t, corpus, mf, grammarBlob)
	if len(outcomes) != 30 {
		t.Fatalf("public incremental outcomes = %d, want 30", len(outcomes))
	}
	digest1 := m4OutcomeDigest(t, outcomes)

	ev, hasEv := spikeEvidenceRoot(t)
	cOracleMatches, ownMatches := 0, 0
	var cOracle incEnvelope
	hasCOracle := loadOptionalJSON(t, ev, hasEv, "spike/results/c-baseline/incremental.json", &cOracle)
	if hasCOracle {
		cOracleMatches = compareM4OutcomesWithOracle(t, "c-baseline", outcomes, &cOracle)
		if cOracle.Incremental.Selected != 30 || cOracle.Incremental.EqualToFull != 30 ||
			cOracle.Incremental.Errors != 0 || len(cOracle.Results) != 30 {
			t.Errorf("C incremental envelope mismatch: %+v summary=%+v results=%d",
				cOracle.Incremental, cOracle.Summary, len(cOracle.Results))
		}
	} else {
		t.Logf("C incremental oracle unavailable; comparing incremental against fresh full parse only")
	}
	var ownOracle incEnvelope
	if loadOptionalJSON(t, ev, hasEv, "spike/results/own-m4/own-incremental.json", &ownOracle) {
		ownMatches = compareM4OutcomesWithOracle(t, "own-m4", outcomes, &ownOracle)
	}

	// Determinism: run the whole 30-step public scenario a second time.
	outcomes2 := runM4PublicScenario(t, corpus, mf, grammarBlob)
	digest2 := m4OutcomeDigest(t, outcomes2)
	if !sameM4Outcomes(outcomes, outcomes2) || digest1 != digest2 {
		t.Errorf("public M4 runs differ: digest %s vs %s", digest1, digest2)
	}
	t.Logf("PARITY-M4-PUBLIC: steps=%d cOracleEqual=%d/30 ownM4Equal=%d/30 deterministic=%v digest=%s cOracle=%v",
		len(outcomes), cOracleMatches, ownMatches, sameM4Outcomes(outcomes, outcomes2), digest1, hasCOracle)
}

type m4InternalOutcome struct {
	CaseID                string
	OldDigestBefore       string
	OldDigestAfterEdit    string
	OldDigestAfterParse   string
	Immutable             bool
	NodeTableDigestInc    string
	NodeTableDigestFull   string
	IncRows               int
	FullRows              int
	NodeTablesEqual       bool
	SexpEqual             bool
	IncSexpSha            string
	FullSexpSha           string
	HasError              bool
	IncrementalEqualsFull bool
	Stats                 parse.ParseStats
}

func replayInternalSetup(
	t *testing.T,
	l *lang.Language,
	script *editScriptDoc,
	upTo int,
	content []byte,
	cur *tree.Tree,
) ([]byte, *tree.Tree) {
	t.Helper()
	for j := 1; j < upTo; j++ {
		step := &script.Steps[j-1]
		if step.Index != j {
			t.Fatalf("setup step index mismatch: array[%d].index = %d", j-1, step.Index)
		}
		for k := range step.Sequential {
			se := step.Sequential[k]
			nt := applySeqEdit(content, se)
			if err := cur.Edit(toInternalEdit(se)); err != nil {
				t.Fatalf("setup step %d edit %d: %v", j, k, err)
			}
			ntree := parseInternalIncremental(t, l, cur, nt, nil)
			cur.Release()
			content = nt
			cur = ntree
		}
		if step.ResultSha256 != "" {
			if got := sha256HexBytes(content); got != step.ResultSha256 {
				t.Fatalf("setup step %d result sha mismatch: script %s, applied %s", j, step.ResultSha256, got)
			}
		}
	}
	return content, cur
}

func runInternalStep(
	t *testing.T,
	l *lang.Language,
	corpus string,
	entry manifestEntry,
	script *editScriptDoc,
	inc manifestSliceInc,
	caseID string,
) m4InternalOutcome {
	t.Helper()
	mstep := validateIncludedStep(t, inc, script, entry)
	input := readCorpusFixture(t, corpus, entry.Path)
	if got := sha256HexBytes(input); got != entry.SHA256 {
		t.Fatalf("%s initial input sha mismatch: manifest %s file %s", caseID, entry.SHA256, got)
	}
	content := input
	setupTree := parseFreshInternal(t, l, content)
	content, setupTree = replayInternalSetup(t, l, script, inc.Step, content, setupTree)
	se := mstep.Sequential[0]
	newText := applySeqEdit(content, se)
	resultSha := sha256HexBytes(newText)
	if mstep.ResultSha256 == "" || resultSha != mstep.ResultSha256 {
		setupTree.Release()
		t.Fatalf("%s result sha mismatch: script %s, applied %s", caseID, mstep.ResultSha256, resultSha)
	}

	oldBefore := setupTree.Digest()
	cp := setupTree.Copy()
	if cp == nil {
		setupTree.Release()
		t.Fatalf("%s: Tree.Copy returned nil", caseID)
	}
	if err := cp.Edit(toInternalEdit(se)); err != nil {
		cp.Release()
		setupTree.Release()
		t.Fatalf("%s: Tree.Edit: %v", caseID, err)
	}
	oldAfterEdit := setupTree.Digest()
	var stats parse.ParseStats
	incTree := parseInternalIncremental(t, l, cp, newText, &stats)
	oldAfterParse := setupTree.Digest()
	cp.Release()
	immutable := oldBefore == oldAfterEdit && oldAfterEdit == oldAfterParse
	if !immutable {
		t.Errorf("%s: old snapshot digest changed: before=%s afterEdit=%s afterParse=%s",
			caseID, oldBefore, oldAfterEdit, oldAfterParse)
	}
	incTreeSexp := incTree.Sexp()
	incHasErr := incTree.HasError()
	incRows, incDigest, err := hashNodeTableCase(incTree, caseID)
	if err != nil {
		incTree.Release()
		setupTree.Release()
		t.Fatalf("%s: incremental node table: %v", caseID, err)
	}
	incTree.Release()

	fullTree := parseFreshInternal(t, l, newText)
	fullSexp := fullTree.Sexp()
	fullHasErr := fullTree.HasError()
	fullRows, fullDigest, err := hashNodeTableCase(fullTree, caseID)
	if err != nil {
		fullTree.Release()
		setupTree.Release()
		t.Fatalf("%s: fresh node table: %v", caseID, err)
	}
	fullTree.Release()
	setupTree.Release()

	incSha := sha256HexString(incTreeSexp)
	fullSha := sha256HexString(fullSexp)
	return m4InternalOutcome{
		CaseID:                caseID,
		OldDigestBefore:       oldBefore,
		OldDigestAfterEdit:    oldAfterEdit,
		OldDigestAfterParse:   oldAfterParse,
		Immutable:             immutable,
		NodeTableDigestInc:    incDigest,
		NodeTableDigestFull:   fullDigest,
		IncRows:               incRows,
		FullRows:              fullRows,
		NodeTablesEqual:       incDigest == fullDigest && incRows == fullRows,
		SexpEqual:             incTreeSexp == fullSexp,
		IncSexpSha:            incSha,
		FullSexpSha:           fullSha,
		HasError:              incHasErr,
		IncrementalEqualsFull: incSha == fullSha && incRows == fullRows && incHasErr == fullHasErr,
		Stats:                 stats,
	}
}

//nolint:gocognit // sequential oracle assertions over the pinned S1 evidence.
func TestM4IncrementalNodeTablesAndDigests(t *testing.T) {
	corpus := spikeCorpusRoot(t)
	mf := loadManifest(t, corpus)
	if len(mf.SliceIncremental.Included) != 30 {
		t.Fatalf("manifest sliceIncremental.included = %d, want 30", len(mf.SliceIncremental.Included))
	}
	l := parityGrammar(t)
	entries := goEntriesByID(mf)
	scripts := goScriptsByID(mf)
	docs := make(map[string]*editScriptDoc, len(scripts))
	outcomes := make([]m4InternalOutcome, 0, len(mf.SliceIncremental.Included))
	for i := range mf.SliceIncremental.Included {
		inc := mf.SliceIncremental.Included[i]
		entry := entries[inc.Target]
		scriptEntry := scripts[inc.ScriptID]
		doc := docs[inc.ScriptID]
		if doc == nil {
			doc = loadEditScript(t, corpus, scriptEntry.Path)
			docs[inc.ScriptID] = doc
		}
		caseID := fmt.Sprintf("%s#%d", inc.ScriptID, inc.Step)
		outcomes = append(outcomes, runInternalStep(t, l, corpus, entry, doc, inc, caseID))
	}
	if len(outcomes) != 30 {
		t.Fatalf("internal incremental outcomes = %d, want 30", len(outcomes))
	}

	var statsFile incStatsFile
	ev, hasEv := spikeEvidenceRoot(t)
	hasStats := loadOptionalJSON(t, ev, hasEv, "spike/results/own-m4/own-incremental-stats.json", &statsFile)
	statsByID := make(map[string]incStatsStep, len(statsFile.Steps))
	for _, st := range statsFile.Steps {
		statsByID[st.CaseID] = st
	}

	immutable, nodeEq, sexpEq, incEq, digestMatch, countMatch := 0, 0, 0, 0, 0, 0
	totalReused, totalBreakdownTop, totalLexed, totalCached := 0, 0, 0, 0
	for i := range outcomes {
		o := &outcomes[i]
		if o.Immutable {
			immutable++
		}
		if o.NodeTablesEqual {
			nodeEq++
		}
		if o.SexpEqual {
			sexpEq++
		}
		if o.IncrementalEqualsFull {
			incEq++
		}
		totalReused += o.Stats.ReusedNodes
		totalBreakdownTop += o.Stats.BreakdownTopOfStack
		totalLexed += o.Stats.LexedTokens
		totalCached += o.Stats.CachedTokenHits
		if hasStats {
			st, ok := statsByID[o.CaseID]
			if !ok {
				t.Errorf("recorded stats lack step %s", o.CaseID)
				continue
			}
			digestOK, countOK := checkRecordedStepDigests(t, o, st)
			if digestOK {
				digestMatch++
			}
			if countOK {
				countMatch++
			}
		}
	}
	if immutable != 30 || nodeEq != 30 || sexpEq != 30 || incEq != 30 {
		t.Errorf("internal M4 totals: immutable=%d nodeTablesEqual=%d sexpEqual=%d incrementalEqualsFull=%d, want 30 each",
			immutable, nodeEq, sexpEq, incEq)
	}
	if hasStats {
		if len(statsFile.Steps) != 30 || digestMatch != 30 || countMatch != 30 {
			t.Errorf("recorded stats comparison: steps=%d digestMatch=%d countMatch=%d, want 30 each",
				len(statsFile.Steps), digestMatch, countMatch)
		}
	}
	// The reused-node totals are diagnostic: compare with the recorded M4 totals
	// and report any drift as a parity finding rather than a silent pass.
	recordedReused, recordedBreakdown, recordedLexed, recordedCached := recordedM4Totals(t, ev, hasEv)
	if hasStats && (recordedReused != totalReused || recordedBreakdown != totalBreakdownTop ||
		recordedLexed != totalLexed || recordedCached != totalCached) {
		t.Errorf("recorded reuse statistics differ: reused %d/%d breakdownTop %d/%d lexed %d/%d cached %d/%d",
			recordedReused, totalReused, recordedBreakdown, totalBreakdownTop,
			recordedLexed, totalLexed, recordedCached, totalCached)
	}
	t.Logf("PARITY-M4-INTERNAL: steps=%d immutable=%d nodeTablesEqual=%d sexpEqual=%d incrementalEqualsFull=%d digestMatch=%d countMatch=%d reusedNodes=%d breakdownTop=%d lexed=%d cachedHits=%d hasStats=%v",
		len(outcomes), immutable, nodeEq, sexpEq, incEq, digestMatch, countMatch,
		totalReused, totalBreakdownTop, totalLexed, totalCached, hasStats)
}

// checkRecordedStepDigests compares one ported step's digests and node counts
// with the recorded S1 M4 stats, reporting mismatches as test errors.
func checkRecordedStepDigests(t *testing.T, o *m4InternalOutcome, st incStatsStep) (digestOK, countOK bool) {
	t.Helper()
	digestOK = st.OldDigestBefore == o.OldDigestBefore && st.OldDigestAfterEdit == o.OldDigestAfterEdit &&
		st.OldDigestAfterParse == o.OldDigestAfterParse &&
		st.NodeTableDigestInc == o.NodeTableDigestInc &&
		st.NodeTableDigestFull == o.NodeTableDigestFull
	if !digestOK {
		t.Errorf("recorded digest mismatch %s: before %s/%s afterEdit %s/%s afterParse %s/%s nodeInc %s/%s nodeFull %s/%s",
			o.CaseID, st.OldDigestBefore, o.OldDigestBefore, st.OldDigestAfterEdit, o.OldDigestAfterEdit,
			st.OldDigestAfterParse, o.OldDigestAfterParse, st.NodeTableDigestInc, o.NodeTableDigestInc,
			st.NodeTableDigestFull, o.NodeTableDigestFull)
	}
	countOK = st.FullNodeCount == o.FullRows && o.FullRows == o.IncRows
	if !countOK {
		t.Errorf("recorded fullNodeCount mismatch %s: recorded %d ours inc=%d full=%d",
			o.CaseID, st.FullNodeCount, o.IncRows, o.FullRows)
	}
	return digestOK, countOK
}

func recordedM4Totals(t *testing.T, ev string, hasEv bool) (reused, breakdown, lexed, cached int) {
	t.Helper()
	data, ok := evidenceFile(t, ev, hasEv, "spike/results/own-m4/own-incremental-stats.json")
	if !ok {
		return 0, 0, 0, 0
	}
	var env struct {
		TotalReusedNodes         int `json:"totalReusedNodes"`
		TotalBreakdownTopOfStack int `json:"totalBreakdownTopOfStack"`
		TotalLexedTokens         int `json:"totalLexedTokens"`
		TotalCachedTokenHits     int `json:"totalCachedTokenHits"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatalf("decode recorded M4 stats totals: %v", err)
	}
	return env.TotalReusedNodes, env.TotalBreakdownTopOfStack, env.TotalLexedTokens, env.TotalCachedTokenHits
}
