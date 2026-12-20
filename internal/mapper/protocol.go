package mapper

import "encoding/json"

// Types below mirror typescript's schemas/contentmapper.schema.json. Positions
// use the encoding chosen in initialize ("utf-8" here).

// InitializeParams is the initialize request.
type InitializeParams struct {
	Locale            string   `json:"locale,omitempty"`
	PositionEncodings []string `json:"positionEncodings"`
}

// InitializeResult is the initialize response.
type InitializeResult struct {
	PositionEncoding string `json:"positionEncoding"`
	DiagnosticSource string `json:"diagnosticSource"`
}

// OpenProjectParams is the openProject request.
type OpenProjectParams struct {
	ConfigFileName  string          `json:"configFileName"`
	ProjectHandle   string          `json:"projectHandle"`
	Options         json.RawMessage `json:"options,omitempty"`
	CompilerOptions json.RawMessage `json:"compilerOptions"`
}

// OpenProjectResult is the openProject response. ConfigIdentity and
// WatchedFiles are only allowed for dynamicConfig mappers.
type OpenProjectResult struct {
	ConfigIdentity    string                   `json:"configIdentity,omitempty"`
	WatchedFiles      []string                 `json:"watchedFiles,omitempty"`
	OptionDiagnostics []OptionDiagnosticResult `json:"optionDiagnostics,omitempty"`
}

// OptionDiagnosticResult reports an invalid mapper option. Path elements are
// property names (string) or array indices (int).
type OptionDiagnosticResult struct {
	Path        []any  `json:"path"`
	MessageText string `json:"messageText"`
	Code        int    `json:"code"`
}

// CloseProjectParams is the closeProject request; its result is null.
type CloseProjectParams struct {
	ProjectHandle string `json:"projectHandle"`
}

// TransformParams is the transform request.
type TransformParams struct {
	FileName      string `json:"fileName"`
	Content       string `json:"content"`
	ProjectHandle string `json:"projectHandle"`
}

// MappedOutput is virtual source text and its mapping to the original.
// Each mapping is [virtualStart, virtualLength, originalStart, originalLength,
// kind, features?].
type MappedOutput struct {
	Text      string  `json:"text"`
	Extension string  `json:"extension"`
	Mappings  [][]int `json:"mappings,omitempty"`
}

// Span map kinds (SpanMapKind).
const (
	SpanVerbatim = 0
	SpanAtom     = 1
	SpanAlias    = 2
)

// TransformResult is the transform response: a MappedOutput plus mapper
// diagnostics in original-source coordinates and optional supplemental inputs.
type TransformResult struct {
	Text         string         `json:"text"`
	Extension    string         `json:"extension"`
	Mappings     [][]int        `json:"mappings,omitempty"`
	Diagnostics  []Diagnostic   `json:"diagnostics,omitempty"`
	Supplemental []MappedOutput `json:"supplemental,omitempty"`
}

// Diagnostic is a mapper-authored error. All four fields are required.
type Diagnostic struct {
	MessageText string `json:"messageText"`
	Start       int    `json:"start"`
	Length      int    `json:"length"`
	Code        int    `json:"code"`
}
