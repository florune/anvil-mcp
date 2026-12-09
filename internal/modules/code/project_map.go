package code

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/florune/anvil-mcp/internal/mcpkit"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pelletier/go-toml/v2"
)

const (
	defaultProjectMapDepth = 3
	maxProjectMapDepth     = 6
	maxProjectMapEntries   = 500
	maxProjectScanFiles    = 10000
	maxLanguageCount       = 15
	maxEntryPoints         = 50
)

type projectMapInput struct {
	Path       string `json:"path,omitempty" jsonschema:"Directory to analyze (default: the workspace root)"`
	MaxDepth   int    `json:"max_depth,omitempty" jsonschema:"Maximum directory depth for the tree view (default 3, max 6)"`
	MaxEntries int    `json:"max_entries,omitempty" jsonschema:"Maximum tree entries to include (default from config, max 500)"`
}

type languageStat struct {
	Extension string `json:"extension"`
	Files     int    `json:"files"`
}

type goModSummary struct {
	Module       string `json:"module,omitempty"`
	GoVersion    string `json:"go_version,omitempty"`
	DirectDeps   int    `json:"direct_deps"`
	IndirectDeps int    `json:"indirect_deps,omitempty"`
}

type packageJSONSummary struct {
	Name        string   `json:"name,omitempty"`
	Version     string   `json:"version,omitempty"`
	Scripts     []string `json:"scripts,omitempty"`
	DepsCount   int      `json:"dependencies_count"`
	DevDepCount int      `json:"dev_dependencies_count"`
}

type cargoTomlSummary struct {
	Name             string `json:"name,omitempty"`
	Edition          string `json:"edition,omitempty"`
	WorkspaceMembers int    `json:"workspace_members,omitempty"`
}

type pyprojectSummary struct {
	Name string `json:"name,omitempty"`
}

type manifestSummaries struct {
	GoMod       *goModSummary       `json:"go_mod,omitempty"`
	PackageJSON *packageJSONSummary `json:"package_json,omitempty"`
	CargoToml   *cargoTomlSummary   `json:"cargo_toml,omitempty"`
	PyProject   *pyprojectSummary   `json:"pyproject_toml,omitempty"`
	Others      []manifestInfo      `json:"others,omitempty"`
}

type projectMapOutput struct {
	Root          string             `json:"root"`
	Tree          string             `json:"tree"`
	TreeEntries   int                `json:"tree_entries"`
	TreeTruncated bool               `json:"tree_truncated"`
	Languages     []languageStat     `json:"languages,omitempty"`
	Manifests     *manifestSummaries `json:"manifests,omitempty"`
	EntryPoints   []string           `json:"entry_points,omitempty"`
	Commands      []projectCommand   `json:"commands,omitempty" jsonschema:"How to build, test and run this project (from package.json, Makefile, go.mod, *.csproj, CI ...)"`
	AgentDocs     []string           `json:"agent_docs,omitempty" jsonschema:"AI instruction files to read first (AGENTS.md, CLAUDE.md, .cursorrules ...)"`
}

func (m *Module) registerProjectMap(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "project_map",
		Description: "Call this FIRST when exploring a repository or directory instead of running multiple directory listing commands. " +
			"Returns a compact directory tree (skipping .git, node_modules, vendor, build artifacts), file counts by extension, " +
			"manifest summaries (go.mod, package.json, Cargo.toml, pyproject.toml, pom.xml, *.csproj/*.sln, build.gradle, composer.json, CMakeLists.txt, requirements.txt), " +
			"entry points, the commands to build/test/run the project, and AI instruction files (AGENTS.md, CLAUDE.md, .cursorrules) to read first.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Project Map",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleProjectMap)
}

func (m *Module) handleProjectMap(ctx context.Context, _ *mcp.CallToolRequest, in projectMapInput) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(in.Path) == "" {
		in.Path = m.guard.Base()
	}
	root, err := m.guard.ResolveExisting(in.Path)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error()), nil, nil
	}
	info, err := os.Stat(root)
	if err != nil {
		return mcpkit.Error("stat path: %v", err), nil, nil
	}
	if !info.IsDir() {
		return mcpkit.Error("path %q is not a directory", in.Path), nil, nil
	}

	maxDepth := in.MaxDepth
	if maxDepth <= 0 {
		maxDepth = defaultProjectMapDepth
	}
	if maxDepth > maxProjectMapDepth {
		maxDepth = maxProjectMapDepth
	}

	maxEntries := in.MaxEntries
	if maxEntries <= 0 {
		maxEntries = m.cfg.MaxTreeEntries
	}
	if maxEntries <= 0 {
		maxEntries = 300
	}
	if maxEntries > maxProjectMapEntries {
		maxEntries = maxProjectMapEntries
	}

	var (
		treeBuf       strings.Builder
		treeEntries   int
		treeTruncated bool
		scannedFiles  int
		langCounts    = make(map[string]int)
		entryPoints   []string
		entrySeen     = make(map[string]struct{})
	)

	treeBuf.WriteString(filepath.Base(root))
	treeBuf.WriteString("/\n")

	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > maxDepth || scannedFiles >= maxProjectScanFiles {
			return nil
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			// Skip unreadable subdirectories gracefully.
			return nil
		}

		// Sort directories first, then files, alphabetically.
		sort.Slice(entries, func(i, j int) bool {
			di := entries[i].IsDir()
			dj := entries[j].IsDir()
			if di != dj {
				return di
			}
			return strings.ToLower(entries[i].Name()) < strings.ToLower(entries[j].Name())
		})

		indent := strings.Repeat("  ", depth)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			fullPath := filepath.Join(dir, name)
			isSymlink := entry.Type()&os.ModeSymlink != 0

			if isSymlink {
				// Reject symlinks escaping allowed roots and never recurse into dir symlinks.
				if _, symErr := m.guard.ResolveExisting(fullPath); symErr != nil {
					continue
				}
				if treeEntries < maxEntries {
					treeBuf.WriteString(indent)
					treeBuf.WriteString(name)
					treeBuf.WriteString(" -> [symlink]\n")
					treeEntries++
				} else {
					treeTruncated = true
				}
				continue
			}

			if entry.IsDir() {
				if isIgnoredDir(name) {
					continue
				}
				if treeEntries < maxEntries {
					treeBuf.WriteString(indent)
					treeBuf.WriteString(name)
					treeBuf.WriteString("/\n")
					treeEntries++
				} else {
					treeTruncated = true
				}
				if depth < maxDepth {
					if err := walk(fullPath, depth+1); err != nil {
						return err
					}
				}
				continue
			}

			// Regular file.
			scannedFiles++
			if treeEntries < maxEntries {
				treeBuf.WriteString(indent)
				treeBuf.WriteString(name)
				treeBuf.WriteString("\n")
				treeEntries++
			} else {
				treeTruncated = true
			}

			ext := strings.ToLower(filepath.Ext(name))
			if ext == "" {
				ext = "(no ext)"
			}
			langCounts[ext]++

			rel, relErr := filepath.Rel(root, fullPath)
			if relErr == nil {
				relSlash := filepath.ToSlash(rel)
				if isEntryPoint(relSlash) && len(entryPoints) < maxEntryPoints {
					if _, exists := entrySeen[relSlash]; !exists {
						entrySeen[relSlash] = struct{}{}
						entryPoints = append(entryPoints, relSlash)
					}
				}
			}
		}
		return nil
	}

	if err := walk(root, 1); err != nil {
		return mcpkit.Error("scan project %q: %v", in.Path, err), nil, nil
	}

	if treeTruncated {
		fmt.Fprintf(&treeBuf, "... (tree truncated at %d entries)\n", maxEntries)
	}

	languages := topLanguages(langCounts, maxLanguageCount)
	sort.Strings(entryPoints)
	manifests := m.parseManifests(root)
	if others := m.otherManifests(root); len(others) > 0 {
		if manifests == nil {
			manifests = &manifestSummaries{}
		}
		manifests.Others = others
	}

	out := projectMapOutput{
		Root:          root,
		Tree:          strings.TrimRight(treeBuf.String(), "\n"),
		TreeEntries:   treeEntries,
		TreeTruncated: treeTruncated,
		Languages:     languages,
		Manifests:     manifests,
		EntryPoints:   entryPoints,
		Commands:      m.detectCommands(root),
		AgentDocs:     detectAgentDocs(root),
	}
	return mcpkit.JSON(out, m.security.MaxOutputBytes), nil, nil
}

func topLanguages(counts map[string]int, limit int) []languageStat {
	if len(counts) == 0 {
		return nil
	}
	stats := make([]languageStat, 0, len(counts))
	for ext, n := range counts {
		stats = append(stats, languageStat{Extension: ext, Files: n})
	}
	sort.Slice(stats, func(i, j int) bool {
		if stats[i].Files != stats[j].Files {
			return stats[i].Files > stats[j].Files
		}
		return stats[i].Extension < stats[j].Extension
	})
	if len(stats) > limit {
		stats = stats[:limit]
	}
	return stats
}

func isEntryPoint(relSlash string) bool {
	parts := strings.Split(relSlash, "/")
	base := parts[len(parts)-1]
	baseLower := strings.ToLower(base)

	// Root-level entry points and build/container files.
	if len(parts) == 1 {
		switch baseLower {
		case "main.go", "makefile", "dockerfile", "docker-compose.yml", "docker-compose.yaml", "manage.py":
			return true
		}
		if strings.HasPrefix(baseLower, "index.") || strings.HasPrefix(baseLower, "main.") || strings.HasPrefix(baseLower, "app.") {
			return true
		}
	}

	// Go cmd/*/main.go (or cmd/*/*/main.go).
	if len(parts) >= 3 && parts[0] == "cmd" && baseLower == "main.go" {
		return true
	}

	// src/main.*, src/index.*, src/app.*, src/lib.rs.
	if len(parts) == 2 && parts[0] == "src" {
		if strings.HasPrefix(baseLower, "main.") || strings.HasPrefix(baseLower, "index.") ||
			strings.HasPrefix(baseLower, "app.") || baseLower == "lib.rs" {
			return true
		}
	}

	return false
}

func (m *Module) parseManifests(root string) *manifestSummaries {
	var summaries manifestSummaries
	var foundAny bool

	if goMod := m.parseGoMod(filepath.Join(root, "go.mod")); goMod != nil {
		summaries.GoMod = goMod
		foundAny = true
	}
	if pkgJSON := m.parsePackageJSON(filepath.Join(root, "package.json")); pkgJSON != nil {
		summaries.PackageJSON = pkgJSON
		foundAny = true
	}
	if cargo := m.parseCargoToml(filepath.Join(root, "Cargo.toml")); cargo != nil {
		summaries.CargoToml = cargo
		foundAny = true
	}
	if py := m.parsePyProject(filepath.Join(root, "pyproject.toml")); py != nil {
		summaries.PyProject = py
		foundAny = true
	}

	if !foundAny {
		return nil
	}
	return &summaries
}

func (m *Module) parseGoMod(path string) *goModSummary {
	resolved, err := m.guard.ResolveExisting(path)
	if err != nil {
		return nil
	}
	data, err := m.readFileLimited(resolved)
	if err != nil {
		return nil
	}

	var (
		res       goModSummary
		inRequire bool
	)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		rawLine := scanner.Text()
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}

		isIndirect := strings.Contains(line, "// indirect")
		// Strip trailing comments for directive parsing.
		codePart := line
		if idx := strings.Index(codePart, "//"); idx >= 0 {
			codePart = strings.TrimSpace(codePart[:idx])
		}
		if codePart == "" {
			continue
		}

		if inRequire {
			if codePart == ")" {
				inRequire = false
				continue
			}
			fields := strings.Fields(codePart)
			if len(fields) >= 2 {
				if isIndirect {
					res.IndirectDeps++
				} else {
					res.DirectDeps++
				}
			}
			continue
		}

		fields := strings.Fields(codePart)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "module":
			if len(fields) >= 2 {
				res.Module = fields[1]
			}
		case "go":
			if len(fields) >= 2 {
				res.GoVersion = fields[1]
			}
		case "require":
			if len(fields) >= 2 && fields[1] == "(" {
				inRequire = true
			} else if len(fields) >= 3 {
				if isIndirect {
					res.IndirectDeps++
				} else {
					res.DirectDeps++
				}
			}
		}
	}
	return &res
}

func (m *Module) parsePackageJSON(path string) *packageJSONSummary {
	resolved, err := m.guard.ResolveExisting(path)
	if err != nil {
		return nil
	}
	data, err := m.readFileLimited(resolved)
	if err != nil {
		return nil
	}

	var parsed struct {
		Name            string            `json:"name"`
		Version         string            `json:"version"`
		Scripts         map[string]string `json:"scripts"`
		Dependencies    map[string]any    `json:"dependencies"`
		DevDependencies map[string]any    `json:"devDependencies"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil
	}

	scripts := make([]string, 0, len(parsed.Scripts))
	for k := range parsed.Scripts {
		scripts = append(scripts, k)
	}
	sort.Strings(scripts)

	return &packageJSONSummary{
		Name:        parsed.Name,
		Version:     parsed.Version,
		Scripts:     scripts,
		DepsCount:   len(parsed.Dependencies),
		DevDepCount: len(parsed.DevDependencies),
	}
}

func (m *Module) parseCargoToml(path string) *cargoTomlSummary {
	resolved, err := m.guard.ResolveExisting(path)
	if err != nil {
		return nil
	}
	data, err := m.readFileLimited(resolved)
	if err != nil {
		return nil
	}

	var parsed struct {
		Package struct {
			Name    string `toml:"name"`
			Edition string `toml:"edition"`
		} `toml:"package"`
		Workspace struct {
			Members []string `toml:"members"`
		} `toml:"workspace"`
	}
	if err := toml.Unmarshal(data, &parsed); err != nil {
		return nil
	}

	if parsed.Package.Name == "" && parsed.Package.Edition == "" && len(parsed.Workspace.Members) == 0 {
		return nil
	}
	return &cargoTomlSummary{
		Name:             parsed.Package.Name,
		Edition:          parsed.Package.Edition,
		WorkspaceMembers: len(parsed.Workspace.Members),
	}
}

func (m *Module) parsePyProject(path string) *pyprojectSummary {
	resolved, err := m.guard.ResolveExisting(path)
	if err != nil {
		return nil
	}
	data, err := m.readFileLimited(resolved)
	if err != nil {
		return nil
	}

	var parsed struct {
		Project struct {
			Name string `toml:"name"`
		} `toml:"project"`
		Tool struct {
			Poetry struct {
				Name string `toml:"name"`
			} `toml:"poetry"`
		} `toml:"tool"`
	}
	if err := toml.Unmarshal(data, &parsed); err != nil {
		return nil
	}

	name := parsed.Project.Name
	if name == "" {
		name = parsed.Tool.Poetry.Name
	}
	if name == "" {
		return nil
	}
	return &pyprojectSummary{Name: name}
}
