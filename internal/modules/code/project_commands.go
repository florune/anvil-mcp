package code

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	maxCommands        = 40
	maxMakeTargets     = 20
	maxCICommands      = 12
	maxCommandTextLen  = 160
	maxManifestReadLen = 512 << 10
)

// projectCommand is one way to build, test or run the project.
type projectCommand struct {
	Command string `json:"command"`
	Source  string `json:"source"`
	Detail  string `json:"detail,omitempty"`
}

// manifestInfo summarizes a manifest that has no dedicated struct.
type manifestInfo struct {
	File    string `json:"file"`
	Kind    string `json:"kind"`
	Summary string `json:"summary,omitempty"`
}

func readSmall(path string) (string, bool) {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() || st.Size() > maxManifestReadLen {
		return "", false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return strings.TrimPrefix(string(b), string(rune(0xFEFF))), true
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxCommandTextLen {
		return s[:maxCommandTextLen] + "…"
	}
	return s
}

// detectCommands collects build/test/run commands from the project root.
func (m *Module) detectCommands(root string) []projectCommand {
	var cmds []projectCommand
	add := func(c projectCommand) {
		if len(cmds) < maxCommands {
			c.Detail = clip(c.Detail)
			cmds = append(cmds, c)
		}
	}

	// package.json scripts, run with the package manager the lockfile implies.
	if s, ok := readSmall(filepath.Join(root, "package.json")); ok {
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		if json.Unmarshal([]byte(s), &pkg) == nil && len(pkg.Scripts) > 0 {
			pm := "npm run"
			switch {
			case exists(filepath.Join(root, "pnpm-lock.yaml")):
				pm = "pnpm"
			case exists(filepath.Join(root, "yarn.lock")):
				pm = "yarn"
			case exists(filepath.Join(root, "bun.lockb")), exists(filepath.Join(root, "bun.lock")):
				pm = "bun run"
			}
			names := make([]string, 0, len(pkg.Scripts))
			for k := range pkg.Scripts {
				names = append(names, k)
			}
			sort.Slice(names, func(i, j int) bool {
				return scriptRank(names[i]) < scriptRank(names[j]) || scriptRank(names[i]) == scriptRank(names[j]) && names[i] < names[j]
			})
			for _, n := range names {
				add(projectCommand{Command: pm + " " + n, Source: "package.json", Detail: pkg.Scripts[n]})
			}
		}
	}

	if s, ok := readSmall(filepath.Join(root, "Makefile")); ok {
		for _, t := range makeTargets(s) {
			add(projectCommand{Command: "make " + t, Source: "Makefile"})
		}
	}
	for _, jf := range []string{"justfile", "Justfile", ".justfile"} {
		if s, ok := readSmall(filepath.Join(root, jf)); ok {
			for _, t := range justRecipes(s) {
				add(projectCommand{Command: "just " + t, Source: jf})
			}
			break
		}
	}
	for _, tf := range []string{"Taskfile.yml", "Taskfile.yaml"} {
		if s, ok := readSmall(filepath.Join(root, tf)); ok {
			for _, t := range taskfileTasks(s) {
				add(projectCommand{Command: "task " + t, Source: tf})
			}
			break
		}
	}

	if exists(filepath.Join(root, "go.mod")) {
		add(projectCommand{Command: "go build ./...", Source: "go.mod"})
		add(projectCommand{Command: "go test ./...", Source: "go.mod"})
		add(projectCommand{Command: "go vet ./...", Source: "go.mod"})
	}
	if exists(filepath.Join(root, "Cargo.toml")) {
		add(projectCommand{Command: "cargo build", Source: "Cargo.toml"})
		add(projectCommand{Command: "cargo test", Source: "Cargo.toml"})
	}
	if sln := firstGlob(root, "*.sln"); sln != "" {
		add(projectCommand{Command: "dotnet build " + sln, Source: sln})
		add(projectCommand{Command: "dotnet test " + sln, Source: sln})
	} else if proj := firstGlob(root, "*.csproj"); proj != "" {
		add(projectCommand{Command: "dotnet build", Source: proj})
		add(projectCommand{Command: "dotnet run", Source: proj})
	}
	if exists(filepath.Join(root, "pom.xml")) {
		mvn := "mvn"
		if exists(filepath.Join(root, "mvnw.cmd")) || exists(filepath.Join(root, "mvnw")) {
			mvn = "mvnw"
		}
		add(projectCommand{Command: mvn + " -q package", Source: "pom.xml"})
		add(projectCommand{Command: mvn + " -q test", Source: "pom.xml"})
	}
	if exists(filepath.Join(root, "build.gradle")) || exists(filepath.Join(root, "build.gradle.kts")) {
		gradle := "gradle"
		if exists(filepath.Join(root, "gradlew.bat")) || exists(filepath.Join(root, "gradlew")) {
			gradle = "gradlew"
		}
		add(projectCommand{Command: gradle + " build", Source: "build.gradle"})
		add(projectCommand{Command: gradle + " test", Source: "build.gradle"})
	}
	if exists(filepath.Join(root, "pyproject.toml")) || exists(filepath.Join(root, "requirements.txt")) || exists(filepath.Join(root, "setup.py")) {
		if exists(filepath.Join(root, "tests")) || exists(filepath.Join(root, "pytest.ini")) || exists(filepath.Join(root, "conftest.py")) {
			add(projectCommand{Command: "python -m pytest", Source: "python project"})
		}
		if exists(filepath.Join(root, "requirements.txt")) {
			add(projectCommand{Command: "python -m pip install -r requirements.txt", Source: "requirements.txt"})
		}
	}
	if exists(filepath.Join(root, "CMakeLists.txt")) {
		add(projectCommand{Command: "cmake -S . -B build", Source: "CMakeLists.txt"})
		add(projectCommand{Command: "cmake --build build", Source: "CMakeLists.txt"})
	}
	for _, script := range []string{"build.ps1", "build.bat", "build.cmd", "build.sh", "make.ps1", "run.ps1", "test.ps1"} {
		if exists(filepath.Join(root, script)) {
			add(projectCommand{Command: script, Source: "root script"})
		}
	}
	for _, c := range ciCommands(root) {
		add(c)
	}
	return cmds
}

// scriptRank puts the scripts an agent most often needs first.
func scriptRank(name string) int {
	order := []string{"dev", "start", "build", "test", "lint", "typecheck", "format", "serve", "preview"}
	for i, o := range order {
		if name == o {
			return i
		}
	}
	for i, o := range order {
		if strings.HasPrefix(name, o) {
			return len(order) + i
		}
	}
	return 100
}

var (
	makeTargetRe = regexp.MustCompile(`(?m)^([A-Za-z0-9][A-Za-z0-9_.-]*)\s*:([^=]|$)`)
	justRecipeRe = regexp.MustCompile(`(?m)^@?([A-Za-z][A-Za-z0-9_-]*)(\s+[^:=\n]*)?:([^=]|$)`)
	ciRunRe      = regexp.MustCompile(`(?m)^\s*-?\s*run:\s*(.+)$`)
)

func makeTargets(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, mt := range makeTargetRe.FindAllStringSubmatch(s, -1) {
		t := mt[1]
		if seen[t] { // the regex already excludes special targets such as .PHONY
			continue
		}
		seen[t] = true
		out = append(out, t)
		if len(out) >= maxMakeTargets {
			break
		}
	}
	return out
}

func justRecipes(s string) []string {
	var out []string
	for _, mt := range justRecipeRe.FindAllStringSubmatch(s, -1) {
		if mt[1] == "set" || mt[1] == "export" || mt[1] == "alias" {
			continue
		}
		out = append(out, mt[1])
		if len(out) >= maxMakeTargets {
			break
		}
	}
	return out
}

// taskfileTasks lists top-level keys under "tasks:" in a Taskfile.
func taskfileTasks(s string) []string {
	var out []string
	in := false
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, "tasks:") {
			in = true
			continue
		}
		if in {
			if line != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
				break
			}
			trimmed := strings.TrimLeft(line, " ")
			indent := len(line) - len(trimmed)
			if indent == 2 && strings.HasSuffix(strings.TrimSpace(trimmed), ":") && !strings.HasPrefix(trimmed, "#") {
				out = append(out, strings.Trim(strings.TrimSuffix(strings.TrimSpace(trimmed), ":"), `"'`))
			}
		}
		if len(out) >= maxMakeTargets {
			break
		}
	}
	return out
}

// ciCommands extracts `run:` steps from GitHub/Gitea workflows: the most
// reliable record of how a project is really built and tested.
func ciCommands(root string) []projectCommand {
	var out []projectCommand
	for _, dir := range []string{".github/workflows", ".gitea/workflows"} {
		entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !(strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml")) {
				continue
			}
			s, ok := readSmall(filepath.Join(root, filepath.FromSlash(dir), name))
			if !ok {
				continue
			}
			for _, mt := range ciRunRe.FindAllStringSubmatch(s, -1) {
				cmd := strings.Trim(strings.TrimSpace(mt[1]), `"'`)
				if cmd == "|" || cmd == ">" || cmd == "" {
					continue
				}
				out = append(out, projectCommand{Command: cmd, Source: dir + "/" + name})
				if len(out) >= maxCICommands {
					return out
				}
			}
		}
	}
	return out
}

func firstGlob(root, pattern string) string {
	matches, _ := filepath.Glob(filepath.Join(root, pattern))
	sort.Strings(matches)
	if len(matches) == 0 {
		return ""
	}
	return filepath.Base(matches[0])
}

var (
	xmlTagRe = func(tag string) *regexp.Regexp {
		return regexp.MustCompile(`<` + tag + `>\s*([^<]+?)\s*</` + tag + `>`)
	}
	pomArtifactRe  = xmlTagRe("artifactId")
	pomVersionRe   = xmlTagRe("version")
	csprojTFMRe    = regexp.MustCompile(`<TargetFrameworks?>\s*([^<]+?)\s*</TargetFrameworks?>`)
	csprojOutRe    = xmlTagRe("OutputType")
	csprojSdkRe    = regexp.MustCompile(`<Project\s+Sdk="([^"]+)"`)
	slnProjectRe   = regexp.MustCompile(`(?m)^Project\("`)
	cmakeProjectRe = regexp.MustCompile(`(?i)project\s*\(\s*([A-Za-z0-9_.-]+)`)
)

// otherManifests summarizes manifests beyond go.mod/package.json/Cargo/pyproject.
func (m *Module) otherManifests(root string) []manifestInfo {
	var out []manifestInfo
	if s, ok := readSmall(filepath.Join(root, "pom.xml")); ok {
		sum := ""
		if a := pomArtifactRe.FindStringSubmatch(s); a != nil {
			sum = a[1]
			if v := pomVersionRe.FindStringSubmatch(s); v != nil {
				sum += " " + v[1]
			}
		}
		out = append(out, manifestInfo{File: "pom.xml", Kind: "maven", Summary: sum})
	}
	for _, g := range []string{"build.gradle", "build.gradle.kts"} {
		if exists(filepath.Join(root, g)) {
			out = append(out, manifestInfo{File: g, Kind: "gradle"})
			break
		}
	}
	slns, _ := filepath.Glob(filepath.Join(root, "*.sln"))
	for _, p := range slns {
		if s, ok := readSmall(p); ok {
			out = append(out, manifestInfo{File: filepath.Base(p), Kind: "dotnet solution", Summary: fmt.Sprintf("%d project(s)", len(slnProjectRe.FindAllString(s, -1)))})
		}
	}
	projs, _ := filepath.Glob(filepath.Join(root, "*.csproj"))
	for _, p := range projs {
		if s, ok := readSmall(p); ok {
			var parts []string
			if v := csprojSdkRe.FindStringSubmatch(s); v != nil {
				parts = append(parts, v[1])
			}
			if v := csprojTFMRe.FindStringSubmatch(s); v != nil {
				parts = append(parts, v[1])
			}
			if v := csprojOutRe.FindStringSubmatch(s); v != nil {
				parts = append(parts, v[1])
			}
			out = append(out, manifestInfo{File: filepath.Base(p), Kind: "dotnet project", Summary: strings.Join(parts, ", ")})
		}
	}
	if s, ok := readSmall(filepath.Join(root, "requirements.txt")); ok {
		n := 0
		for _, l := range strings.Split(s, "\n") {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") && !strings.HasPrefix(l, "-") {
				n++
			}
		}
		out = append(out, manifestInfo{File: "requirements.txt", Kind: "python", Summary: fmt.Sprintf("%d requirement(s)", n)})
	}
	if s, ok := readSmall(filepath.Join(root, "composer.json")); ok {
		var c struct {
			Name    string            `json:"name"`
			Require map[string]string `json:"require"`
		}
		_ = json.Unmarshal([]byte(s), &c)
		out = append(out, manifestInfo{File: "composer.json", Kind: "php", Summary: strings.TrimSpace(fmt.Sprintf("%s %d requirement(s)", c.Name, len(c.Require)))})
	}
	if s, ok := readSmall(filepath.Join(root, "CMakeLists.txt")); ok {
		sum := ""
		if v := cmakeProjectRe.FindStringSubmatch(s); v != nil {
			sum = v[1]
		}
		out = append(out, manifestInfo{File: "CMakeLists.txt", Kind: "cmake", Summary: sum})
	}
	return out
}

// detectAgentDocs lists AI instruction files an agent should read first.
func detectAgentDocs(root string) []string {
	var out []string
	for _, f := range []string{
		"AGENTS.md", "AGENT.md", "CLAUDE.md", "GEMINI.md", ".cursorrules", ".windsurfrules",
		".github/copilot-instructions.md", "CONTRIBUTING.md",
	} {
		if exists(filepath.Join(root, filepath.FromSlash(f))) {
			out = append(out, f)
		}
	}
	for _, dir := range []string{".cursor/rules", ".claude/rules"} {
		entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				out = append(out, dir+"/"+e.Name())
			}
		}
	}
	return out
}
