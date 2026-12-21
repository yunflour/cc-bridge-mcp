package masking

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/x500x/local-mcp-go/internal/redact"
)

// SetKind matches yetone/magpie's masking settings export format for direct interoperability.
const SetKind = "magpie-masking"

// Set is the Magpie-compatible portable JSON format for masking settings import/export.
type Set struct {
	Kind     string            `json:"kind"`
	Version  int               `json:"version"`
	Secrets  bool              `json:"redact"`
	Shape    bool              `json:"shape"`
	Personal bool              `json:"personal"`
	Kinds    map[string]bool   `json:"kinds"`
	Words    []string          `json:"words"`
	AnyCase  bool              `json:"anyCase"`
	Whole    bool              `json:"whole"`
	Rules    []redact.Rule     `json:"rules"`
	Actions  map[string]string `json:"actions"`
	Allow    []string          `json:"allow"`
	Model    *SetModel         `json:"model,omitempty"`
	Images   *SetImages        `json:"images,omitempty"`
}

// SetImages controls OCR image masking in a Set.
type SetImages struct {
	On     bool `json:"on"`
	Strict bool `json:"strict"`
}

// SetModel is preserved for full Magpie JSON format compatibility.
type SetModel struct {
	On     bool               `json:"on"`
	Name   string             `json:"name"`
	Scores map[string]float64 `json:"scores"`
}

// ErrNotASet indicates the input is not a valid Magpie masking settings JSON payload.
var ErrNotASet = errors.New("not a valid magpie-masking settings JSON payload")

// Export converts Settings into a Magpie-compatible Set.
func Export(st Settings) Set {
	s := Set{
		Kind:     SetKind,
		Version:  1,
		Secrets:  st.Redact,
		Shape:    st.RedactShape,
		Personal: st.RedactPersonal,
		Kinds:    orEmpty(st.RedactKinds),
		Words:    slices.Clone(st.RedactWords),
		AnyCase:  st.RedactWordsAnyCase,
		Whole:    st.RedactWordsWhole,
		Rules:    slices.Clone(st.RedactRules),
		Actions:  orEmpty(st.RedactActions),
		Allow:    slices.Clone(st.RedactAllow),
		Model:    &SetModel{On: false, Name: "", Scores: map[string]float64{}},
		Images:   &SetImages{On: !st.RedactImagesOff, Strict: st.RedactImagesStrict},
	}
	if s.Words == nil {
		s.Words = []string{}
	}
	if s.Rules == nil {
		s.Rules = []redact.Rule{}
	}
	if s.Allow == nil {
		s.Allow = []string{}
	}
	return s
}

func orEmpty[V any](m map[string]V) map[string]V {
	if m == nil {
		return map[string]V{}
	}
	return maps.Clone(m)
}

// ExportText returns indented Magpie-compatible JSON for Settings.
func ExportText(st Settings) string {
	b, err := json.MarshalIndent(Export(st), "", "  ")
	if err != nil {
		return ""
	}
	return string(b)
}

// ParseSet validates and decodes a Magpie-compatible masking Set JSON payload.
func ParseSet(b []byte) (Set, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var s Set
	if err := dec.Decode(&s); err != nil || dec.More() {
		return Set{}, ErrNotASet
	}
	if s.Kind != SetKind || s.Version != 1 {
		return Set{}, ErrNotASet
	}
	for _, w := range s.Words {
		if strings.TrimSpace(w) == "" {
			return Set{}, errors.New("a masked word is empty")
		}
	}
	return s, nil
}

// Apply replaces masking fields in st with those from s.
func (s Set) Apply(st *Settings) {
	st.Redact = s.Secrets
	st.RedactShape = s.Shape
	st.RedactPersonal = s.Personal
	st.RedactKinds = nilIfEmpty(s.Kinds)
	st.RedactWords = slices.Clone(s.Words)
	if len(st.RedactWords) == 0 {
		st.RedactWords = nil
	}
	st.RedactWordsAnyCase = s.AnyCase
	st.RedactWordsWhole = s.Whole
	st.RedactRules = slices.Clone(s.Rules)
	if len(st.RedactRules) == 0 {
		st.RedactRules = nil
	}
	st.RedactActions = nilIfEmpty(s.Actions)
	st.RedactAllow = slices.Clone(s.Allow)
	if len(st.RedactAllow) == 0 {
		st.RedactAllow = nil
	}
	st.RedactImagesOff = false
	st.RedactImagesStrict = false
	if s.Images != nil {
		st.RedactImagesOff = !s.Images.On
		st.RedactImagesStrict = s.Images.Strict
	}
}

func nilIfEmpty[V any](m map[string]V) map[string]V {
	if len(m) == 0 {
		return nil
	}
	return maps.Clone(m)
}

// ImportSet parses and applies a Magpie-compatible masking Set JSON payload.
func (m *Manager) ImportSet(data []byte) (Settings, error) {
	s, err := ParseSet(data)
	if err != nil {
		return m.Settings(), err
	}
	return m.Update(func(st *Settings) error {
		s.Apply(st)
		return nil
	})
}
