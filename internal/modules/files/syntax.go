package files

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"

	"github.com/florune/anvil-mcp/internal/textenc"

	"github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"
)

// syntaxWarnings reports when an edit turns a syntactically valid file into an
// invalid one. Files that were already invalid are not reported (the model may
// be mid-way through a multi-step change).
func syntaxWarnings(path string, before, after []byte) []string {
	check := syntaxChecker(path)
	if check == nil {
		return nil
	}
	beforeText, _, err := textenc.Decode(before)
	if err != nil || check(beforeText) != nil {
		return nil
	}
	afterText, _, err := textenc.Decode(after)
	if err != nil {
		return nil
	}
	if err := check(afterText); err != nil {
		return []string{"syntax: the file no longer parses after this edit: " + firstLine(err.Error()) + " (written anyway; fix it in the next edit if this was not intended)"}
	}
	return nil
}

func syntaxChecker(path string) func(string) error {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json":
		return func(s string) error {
			var v any
			return json.Unmarshal([]byte(s), &v)
		}
	case ".yaml", ".yml":
		return func(s string) error {
			var v any
			return yaml.Unmarshal([]byte(s), &v)
		}
	case ".toml":
		return func(s string) error {
			var v any
			return toml.Unmarshal([]byte(s), &v)
		}
	case ".go":
		return func(s string) error {
			_, err := parser.ParseFile(token.NewFileSet(), path, s, parser.AllErrors)
			return err
		}
	}
	return nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
