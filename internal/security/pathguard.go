package security

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// ErrPathOutsideRoots is returned when a resolved path escapes all configured allowed roots.
var ErrPathOutsideRoots = errors.New("path is outside allowed roots")

// Guard enforces filesystem confinement to a set of allowed root directories.
type Guard struct {
	roots      []string // canonical display roots
	normKeys   []string // normalized comparison roots
	mu         sync.RWMutex
	base       string // directory that relative input paths resolve against
	baseSource string // where base came from (config, client_roots, cwd, first_root)
}

// SetBase sets the directory relative paths are resolved against. It must lie
// inside an allowed root; otherwise the first allowed root is used.
func (g *Guard) SetBase(dir string) {
	if !g.TrySetBase(dir, "configured") {
		g.mu.Lock()
		if len(g.roots) > 0 {
			g.base, g.baseSource = g.roots[0], "first_root"
		}
		g.mu.Unlock()
	}
}

// TrySetBase sets the base directory only if dir exists and lies inside an
// allowed root. source describes where it came from (shown by anvil_info).
func (g *Guard) TrySetBase(dir, source string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return false
	}
	resolved = normalizeDriveLetter(filepath.Clean(resolved))
	if info, err := os.Stat(resolved); err != nil || !info.IsDir() || !g.isAllowed(resolved) {
		return false
	}
	g.mu.Lock()
	g.base, g.baseSource = resolved, source
	g.mu.Unlock()
	return true
}

// Base returns the directory relative paths are resolved against.
func (g *Guard) Base() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.base == "" && len(g.roots) > 0 {
		return g.roots[0]
	}
	return g.base
}

// BaseSource reports where the base directory came from.
func (g *Guard) BaseSource() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.base == "" {
		return "first_root"
	}
	return g.baseSource
}

// NewGuard creates a Guard confined to the provided allowed root directories.
// At least one valid directory root must be supplied.
func NewGuard(allowedRoots []string) (*Guard, error) {
	if len(allowedRoots) == 0 {
		return nil, errors.New("at least one allowed root is required")
	}

	g := &Guard{
		roots:    make([]string, 0, len(allowedRoots)),
		normKeys: make([]string, 0, len(allowedRoots)),
	}
	seen := make(map[string]struct{}, len(allowedRoots))

	for _, raw := range allowedRoots {
		if err := validateRawPath(raw); err != nil {
			return nil, fmt.Errorf("invalid allowed root %q: %w", raw, err)
		}
		abs, err := filepath.Abs(raw)
		if err != nil {
			return nil, fmt.Errorf("resolve allowed root %q: %w", raw, err)
		}
		cleaned := normalizeDriveLetter(filepath.Clean(abs))

		if info, statErr := os.Stat(cleaned); statErr == nil {
			if !info.IsDir() {
				return nil, fmt.Errorf("allowed root %q is not a directory", raw)
			}
			resolved, evalErr := filepath.EvalSymlinks(cleaned)
			if evalErr != nil {
				return nil, fmt.Errorf("eval symlinks for allowed root %q: %w", raw, evalErr)
			}
			cleaned = normalizeDriveLetter(filepath.Clean(resolved))
		} else if errors.Is(statErr, os.ErrNotExist) {
			resolved, ancestorErr := resolveWithMissingTail(cleaned)
			if ancestorErr != nil {
				return nil, fmt.Errorf("resolve ancestor for allowed root %q: %w", raw, ancestorErr)
			}
			cleaned = normalizeDriveLetter(filepath.Clean(resolved))
		} else {
			return nil, fmt.Errorf("stat allowed root %q: %w", raw, statErr)
		}

		key := normalizeForCompare(cleaned)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		g.roots = append(g.roots, cleaned)
		g.normKeys = append(g.normKeys, key)
	}

	if len(g.roots) == 0 {
		return nil, errors.New("no valid allowed roots configured")
	}
	return g, nil
}

// AllowedRoots returns a copy of the canonical allowed root directories.
func (g *Guard) AllowedRoots() []string {
	out := make([]string, len(g.roots))
	copy(out, g.roots)
	return out
}

// ResolveExisting validates that path exists, resolves all symlinks, and verifies
// the final target resides inside one of the allowed roots.
func (g *Guard) ResolveExisting(path string) (string, error) {
	cleaned, err := g.cleanAbsInput(path)
	if err != nil {
		return "", err
	}

	resolved, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", g.notExistError(path, cleaned)
		}
		return "", fmt.Errorf("resolve path %q: %w", path, err)
	}
	resolved = normalizeDriveLetter(filepath.Clean(resolved))

	if !g.isAllowed(resolved) {
		return "", fmt.Errorf("%w: %q (allowed roots: %s)", ErrPathOutsideRoots, path, strings.Join(g.roots, ", "))
	}
	return resolved, nil
}

// ResolveForWrite validates a target path whose leaf (or trailing subdirectories)
// may not exist yet. It resolves the nearest existing ancestor via EvalSymlinks,
// rejects dangling symlinks, and verifies the final target resides inside allowed roots.
func (g *Guard) ResolveForWrite(path string) (string, error) {
	cleaned, err := g.cleanAbsInput(path)
	if err != nil {
		return "", err
	}

	resolved, err := resolveWithMissingTail(cleaned)
	if err != nil {
		return "", fmt.Errorf("resolve write path %q: %w", path, err)
	}
	resolved = normalizeDriveLetter(filepath.Clean(resolved))

	if !g.isAllowed(resolved) {
		return "", fmt.Errorf("%w: %q (allowed roots: %s)", ErrPathOutsideRoots, path, strings.Join(g.roots, ", "))
	}
	return resolved, nil
}

func (g *Guard) isAllowed(cleanAbsPath string) bool {
	cand := normalizeForCompare(cleanAbsPath)
	for _, root := range g.normKeys {
		if isWithinRoot(cand, root) {
			return true
		}
	}
	return false
}

// resolveWithMissingTail walks up from cleaned until it finds an existing path component
// (checked via Lstat so dangling symlinks are detected and rejected), resolves symlinks
// on that existing component, and rejoins the non-existent tail segments.
func resolveWithMissingTail(cleaned string) (string, error) {
	curr := cleaned
	var tail []string

	for {
		info, err := os.Lstat(curr)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				// Must resolve cleanly; dangling symlinks are rejected for safety.
				resolved, evalErr := filepath.EvalSymlinks(curr)
				if evalErr != nil {
					return "", fmt.Errorf("rejecting dangling or unresolvable symlink %q: %w", curr, evalErr)
				}
				curr = resolved
			} else {
				resolved, evalErr := filepath.EvalSymlinks(curr)
				if evalErr != nil {
					return "", fmt.Errorf("eval symlinks %q: %w", curr, evalErr)
				}
				curr = resolved
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}

		parent := filepath.Dir(curr)
		if parent == curr {
			return "", fmt.Errorf("no existing ancestor directory found for %q", cleaned)
		}
		tail = append(tail, filepath.Base(curr))
		curr = parent
	}

	// Rejoin tail in reverse order.
	parts := make([]string, 0, 1+len(tail))
	parts = append(parts, curr)
	for i := len(tail) - 1; i >= 0; i-- {
		if tail[i] == ".." || tail[i] == "." || tail[i] == "" {
			return "", fmt.Errorf("invalid path component %q", tail[i])
		}
		parts = append(parts, tail[i])
	}
	return filepath.Clean(filepath.Join(parts...)), nil
}

// cleanAbsInput normalizes user input: trims quotes/whitespace, expands "~",
// converts MSYS/Git-Bash drive paths ("/d/work" -> "D:\work") on Windows, and
// resolves relative paths against the guard's base directory (not the process CWD).
func (g *Guard) cleanAbsInput(raw string) (string, error) {
	if err := validateRawPath(raw); err != nil {
		return "", err
	}
	raw = normalizeUserPath(raw)
	var abs string
	var err error
	if filepath.IsAbs(raw) || filepath.VolumeName(raw) != "" {
		abs, err = filepath.Abs(raw)
	} else {
		abs, err = filepath.Abs(filepath.Join(g.Base(), raw))
	}
	if err != nil {
		return "", fmt.Errorf("resolve absolute path %q: %w", raw, err)
	}
	cleaned := normalizeDriveLetter(filepath.Clean(abs))
	if err := rejectWindowsADS(cleaned); err != nil {
		return "", err
	}
	return cleaned, nil
}

func validateRawPath(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return errors.New("path must not be empty")
	}
	if strings.ContainsRune(raw, '\x00') {
		return errors.New("path must not contain NUL bytes")
	}
	return nil
}

// rejectWindowsADS rejects NTFS Alternate Data Streams (colon outside drive prefix) on Windows.
func rejectWindowsADS(cleaned string) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	vol := filepath.VolumeName(cleaned)
	rest := cleaned[len(vol):]
	if strings.ContainsRune(rest, ':') {
		return fmt.Errorf("alternate data streams are not allowed: %q", cleaned)
	}
	return nil
}

func isWithinRoot(candNorm, rootNorm string) bool {
	if candNorm == rootNorm {
		return true
	}
	sep := string(filepath.Separator)
	if strings.HasSuffix(rootNorm, sep) {
		return strings.HasPrefix(candNorm, rootNorm)
	}
	return strings.HasPrefix(candNorm, rootNorm+sep)
}

func normalizeForCompare(p string) string {
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}

func normalizeDriveLetter(p string) string {
	if runtime.GOOS == "windows" && len(p) >= 2 && p[1] == ':' && p[0] >= 'a' && p[0] <= 'z' {
		return strings.ToUpper(p[:1]) + p[1:]
	}
	return p
}
