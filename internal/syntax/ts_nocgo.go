//go:build !cgo

package syntax

func treeSitterAvailable() bool { return false }

func tsSupports(string) bool { return false }

func tsOutline(string, []byte) ([]Decl, error) { return nil, ErrUnsupported }

func tsFindSymbol(string, []byte, string, bool) ([]SymbolHit, error) { return nil, ErrUnsupported }
