// Package globx matches case-insensitive globs with ** support. Patterns
// without a slash match the base name; patterns with a slash match the
// slash-separated relative path ("src/**/*.ts", "**/test/*.go").
package globx

import (
	"fmt"
	"path"
	"regexp"
	"strings"
	"sync"
)

var cache sync.Map // pattern -> *regexp.Regexp

// Validate reports whether pattern is a well-formed glob.
func Validate(pattern string) error {
	_, err := compile(strings.ToLower(pattern))
	return err
}

// Match reports whether baseName / relSlash matches pattern (case-insensitive).
func Match(pattern, baseName, relSlash string) bool {
	p := strings.ToLower(strings.TrimPrefix(strings.ReplaceAll(pattern, `\`, "/"), "./"))
	if !strings.Contains(p, "/") {
		ok, _ := path.Match(p, strings.ToLower(baseName))
		return ok
	}
	re, err := compile(p)
	if err != nil {
		return false
	}
	return re.MatchString(strings.ToLower(relSlash))
}

func compile(p string) (*regexp.Regexp, error) {
	if v, ok := cache.Load(p); ok {
		return v.(*regexp.Regexp), nil
	}
	if !strings.Contains(p, "/") {
		if _, err := path.Match(p, ""); err != nil {
			return nil, err
		}
	}
	re, err := ToRegexp(p)
	if err != nil {
		return nil, err
	}
	cache.Store(p, re)
	return re, nil
}

// ToRegexp converts a slash glob with ** support into an anchored regexp.
func ToRegexp(glob string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		switch c {
		case '*':
			if i+1 < len(glob) && glob[i+1] == '*' {
				if i+2 < len(glob) && glob[i+2] == '/' {
					b.WriteString("(?:.*/)?") // **/ = zero or more directories
					i += 2
				} else {
					b.WriteString(".*")
					i++
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		case '[':
			end := strings.IndexByte(glob[i:], ']')
			if end < 0 {
				return nil, fmt.Errorf("unclosed '[' in %q", glob)
			}
			b.WriteString(glob[i : i+end+1])
			i += end
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}
