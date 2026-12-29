package parity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/viridarius/treesitter/internal/lang"
	"github.com/viridarius/treesitter/internal/parse"
	"github.com/viridarius/treesitter/internal/tree"
)

// Pinned S1 oracle results reproduced by the ported engine (docs/dev/spike/report.md
// §3.2, parity-ledger.md C3/C4/C7). The hashes are over the exact C harness
// node-table JSONL bytes produced by internal/parity.
const (
	m2ParseInputsExpectedSHA256 = "033c7f5fd918780be085f5c8791467af6408c3aea3e742e4a2cc00e6e74dc3b8"
	m2ParseInputsExpectedRows   = 992824
	m2CorpusExpectedSHA256      = "d4b4d282d9ee5ec44083a964aea7330ba45f3262a7757c40c9d14cfc4a6fde5b"
	m2CorpusExpectedRows        = 3550
	m2ParseInputsExpectedCases  = 42
	m2CorpusExpectedRuns        = 67
)

// Fixture roots. The spike corpus and evidence are private (gitignored) and
// absent in a public checkout, so tests that need them skip cleanly.
//
//	TREESITTER_SPIKE_CORPUS   dir containing corpus-manifest.json and corpus/
//	                          (default <module root>/docs/dev/spike)
//	TREESITTER_SPIKE_EVIDENCE dir containing spike/results and agents/
//	                          (default <module root>/tmp)
const (
	envSpikeCorpus   = "TREESITTER_SPIKE_CORPUS"
	envSpikeEvidence = "TREESITTER_SPIKE_EVIDENCE"
)

func moduleRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func spikeCorpusRoot(t *testing.T) string {
	t.Helper()
	if v := os.Getenv(envSpikeCorpus); v != "" {
		if _, err := os.Stat(filepath.Join(v, "corpus-manifest.json")); err != nil {
			t.Fatalf("%s=%s: %v", envSpikeCorpus, v, err)
		}
		return v
	}
	p := filepath.Join(moduleRoot(t), "docs", "dev", "spike")
	if _, err := os.Stat(filepath.Join(p, "corpus-manifest.json")); err != nil {
		t.Skipf("private spike corpus unavailable at %s: %v", p, err)
	}
	return p
}

func spikeEvidenceRoot(t *testing.T) (string, bool) {
	t.Helper()
	if v := os.Getenv(envSpikeEvidence); v != "" {
		if _, err := os.Stat(v); err != nil {
			t.Fatalf("%s=%s: %v", envSpikeEvidence, v, err)
		}
		return v, true
	}
	p := filepath.Join(moduleRoot(t), "tmp")
	if _, err := os.Stat(p); err != nil {
		return "", false
	}
	return p, true
}

// readOptionalFile reads path and reports whether it exists.
func readOptionalFile(t *testing.T, path string) ([]byte, bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false
		}
		t.Fatalf("read %s: %v", path, err)
	}
	return data, true
}

// evidenceFile reads an evidence fixture relative to the evidence root. A
// missing evidence tree returns (nil, false) without failing so tests can log
// the missing oracle and continue with pinned checks.
func evidenceFile(t *testing.T, ev string, hasEv bool, rel string) ([]byte, bool) {
	t.Helper()
	if !hasEv {
		return nil, false
	}
	return readOptionalFile(t, filepath.Join(ev, filepath.FromSlash(rel)))
}

type manifestEntry struct {
	ID       string `json:"id"`
	Language string `json:"language"`
	Kind     string `json:"kind"`
	Path     string `json:"path"`
	SHA256   string `json:"sha256"`
	Bytes    int64  `json:"bytes"`
}

type corpusTest struct {
	UnitID             string   `json:"unitId"`
	EntryID            string   `json:"entryId"`
	TestIndex          int      `json:"testIndex"`
	Name               string   `json:"name"`
	Dialect            string   `json:"dialect"`
	Dialects           []string `json:"dialects"`
	InputPath          string   `json:"inputPath"`
	InputSha256        string   `json:"inputSha256"`
	InputBytes         int64    `json:"inputBytes"`
	ExpectedSexp       string   `json:"expectedSexp"`
	ExpectedSexpSha256 string   `json:"expectedSexpSha256"`
	Markers            struct {
		Error bool `json:"error"`
	} `json:"markers"`
	Disposition string `json:"disposition"`
}

type manifestEditScript struct {
	ID       string `json:"id"`
	Language string `json:"language"`
	Dialect  string `json:"dialect"`
	Path     string `json:"path"`
	Target   string `json:"target"`
	Steps    int    `json:"steps"`
	Title    string `json:"title"`
}

type manifestSliceInc struct {
	ScriptID string `json:"scriptId"`
	Step     int    `json:"step"`
	Edits    int    `json:"edits"`
	Target   string `json:"target"`
	Kind     string `json:"kind"`
}

type manifest struct {
	Entries          []manifestEntry      `json:"entries"`
	CorpusTests      []corpusTest         `json:"corpusTests"`
	EditScripts      []manifestEditScript `json:"editScripts"`
	SliceIncremental struct {
		Included []manifestSliceInc `json:"included"`
	} `json:"sliceIncremental"`
}

type pointJSON struct {
	Row    uint32 `json:"row"`
	Column uint32 `json:"column"`
}

// seqEdit is one sequential edit of an edit script (docs/dev/spike/corpus.md §4).
type seqEdit struct {
	StartByte     uint32    `json:"startByte"`
	OldEndByte    uint32    `json:"oldEndByte"`
	NewEndByte    uint32    `json:"newEndByte"`
	StartPoint    pointJSON `json:"startPoint"`
	OldEndPoint   pointJSON `json:"oldEndPoint"`
	NewEndPoint   pointJSON `json:"newEndPoint"`
	DeletedLength *int64    `json:"deletedLength"`
	InsertedText  string    `json:"insertedText"`
}

type editScriptStep struct {
	Index        int       `json:"index"`
	Description  string    `json:"description"`
	Sequential   []seqEdit `json:"sequential"`
	ResultSha256 string    `json:"resultSha256"`
	ResultBytes  *int64    `json:"resultBytes"`
}

type editScriptDoc struct {
	ID            string `json:"id"`
	InitialSha256 string `json:"initialSha256"`
	Target        struct {
		Sha256 string `json:"sha256"`
	} `json:"target"`
	Steps []editScriptStep `json:"steps"`
}

func loadManifest(t *testing.T, corpusRoot string) *manifest {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(corpusRoot, "corpus-manifest.json"))
	if err != nil {
		t.Fatalf("read corpus manifest: %v", err)
	}
	var mf manifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("decode corpus manifest: %v", err)
	}
	return &mf
}

func readCorpusFixture(t *testing.T, corpusRoot, rel string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(corpusRoot, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read corpus fixture %s: %v", rel, err)
	}
	return data
}

// goParseEntries returns the 42 Go parse-input entries in manifest order,
// matching the own/C harness selection (kind query/upstream-corpus/
// upstream-errors are excluded).
func goParseEntries(mf *manifest) []manifestEntry {
	var out []manifestEntry
	for _, e := range mf.Entries {
		if e.Language != "go" {
			continue
		}
		switch e.Kind {
		case "query", "upstream-corpus", "upstream-errors":
			continue
		}
		out = append(out, e)
	}
	return out
}

type corpusRun struct {
	caseID string
	unit   *corpusTest
}

// goCorpusRuns returns the 67 Go dialect runs in manifest order with the
// harness case-id convention (unitId, suffixed with @dialect when the unit
// runs in a dialect other than its own).
func goCorpusRuns(mf *manifest) []corpusRun {
	var out []corpusRun
	for i := range mf.CorpusTests {
		ct := &mf.CorpusTests[i]
		if ct.Disposition != "executed" {
			continue
		}
		dialects := ct.Dialects
		if len(dialects) == 0 {
			dialects = []string{ct.Dialect}
		}
		for _, d := range dialects {
			if d != "go" {
				continue
			}
			caseID := ct.UnitID
			if d != ct.Dialect {
				caseID += "@" + d
			}
			out = append(out, corpusRun{caseID: caseID, unit: ct})
		}
	}
	return out
}

func goEntriesByID(mf *manifest) map[string]manifestEntry {
	out := make(map[string]manifestEntry, len(mf.Entries))
	for _, e := range mf.Entries {
		out[e.ID] = e
	}
	return out
}

func goScriptsByID(mf *manifest) map[string]manifestEditScript {
	out := make(map[string]manifestEditScript, len(mf.EditScripts))
	for _, s := range mf.EditScripts {
		out[s.ID] = s
	}
	return out
}

func loadEditScript(t *testing.T, corpusRoot, rel string) *editScriptDoc {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(corpusRoot, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read edit script %s: %v", rel, err)
	}
	var doc editScriptDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode edit script %s: %v", rel, err)
	}
	return &doc
}

// applySeqEdit mirrors inc_apply_edit in tmp/spike/c/harness.c: replace the
// byte range [StartByte, OldEndByte) of text with InsertedText.
func applySeqEdit(text []byte, e seqEdit) []byte {
	out := make([]byte, 0, len(text)-int(e.OldEndByte-e.StartByte)+len(e.InsertedText))
	out = append(out, text[:e.StartByte]...)
	out = append(out, e.InsertedText...)
	out = append(out, text[e.OldEndByte:]...)
	return out
}

// isFieldWord reports whether s is a non-empty field-name word ([A-Za-z0-9_]+).
func isFieldWord(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isUpper := c >= 'A' && c <= 'Z'
		isLower := c >= 'a' && c <= 'z'
		if !isDigit && !isUpper && !isLower && c != '_' {
			return false
		}
	}
	return true
}

// stripSexpFields removes field names from a raw S-expression, mirroring the
// harness conformance rule for sexp-stripped upstream corpus tests.
func stripSexpFields(sexp string) string {
	var b strings.Builder
	b.Grow(len(sexp))
	remaining := sexp
	for {
		pos := strings.Index(remaining, ": (")
		if pos < 0 {
			break
		}
		space := strings.LastIndexByte(remaining[:pos], ' ')
		if space >= 0 && isFieldWord(remaining[space+1:pos]) {
			b.WriteString(remaining[:space+1])
			b.WriteByte('(')
			remaining = remaining[pos+3:]
			continue
		}
		b.WriteString(remaining[:pos+3])
		remaining = remaining[pos+3:]
	}
	b.WriteString(remaining)
	return b.String()
}

func sha256HexBytes(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func sha256HexString(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func fileSHA256(t *testing.T, path string) (string, int64) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil {
			t.Errorf("close %s: %v", path, cerr)
		}
	}()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		t.Fatalf("hash %s: %v", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), n
}

// parseFreshInternal parses data with the ported internal engine using a
// fresh parser per call, matching the M2/M4/M5 harness wrapper.
func parseFreshInternal(t *testing.T, l *lang.Language, data []byte) *tree.Tree {
	t.Helper()
	p := parse.New(l, nil)
	tr, err := p.Parse(context.Background(), paritySource(data), nil)
	if err != nil {
		t.Fatalf("internal parse (%d bytes): %v", len(data), err)
	}
	return tr
}

// writeNodeTable walks the visible tree and writes the S7 node-table rows as
// JSONL to w, returning the row count.
func writeNodeTable(tr *tree.Tree, caseID string, w io.Writer) (int, error) {
	nw := NewNodeTableJSONLWriter(w)
	n, err := WalkNodeTable(tr, caseID, nw.WriteRow)
	if err != nil {
		return n, err
	}
	if err := nw.Flush(); err != nil {
		return n, err
	}
	return n, nil
}

type countingWriter struct {
	n *int64
}

func (c countingWriter) Write(p []byte) (int, error) {
	*c.n += int64(len(p))
	return len(p), nil
}
