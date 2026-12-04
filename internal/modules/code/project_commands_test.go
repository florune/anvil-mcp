package code

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectMapCommandsManifestsAgentDocs(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "package.json"), `{"name":"web","scripts":{"lint":"eslint .","dev":"vite","build":"vite build","zzz":"echo"}}`)
	writeTestFile(t, filepath.Join(root, "pnpm-lock.yaml"), "lockfileVersion: 9\n")
	writeTestFile(t, filepath.Join(root, "Makefile"), ".PHONY: build test\nVERSION := 1\nbuild:\n\tgo build\ntest: build\n\tgo test\n")
	writeTestFile(t, filepath.Join(root, "App.csproj"), `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><OutputType>Exe</OutputType><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	writeTestFile(t, filepath.Join(root, "pom.xml"), "<project><artifactId>demo-api</artifactId><version>1.2.0</version></project>")
	writeTestFile(t, filepath.Join(root, "requirements.txt"), "# deps\nflask==3.0\nrequests\n-r dev.txt\n")
	writeTestFile(t, filepath.Join(root, ".github", "workflows", "ci.yml"), "jobs:\n  t:\n    steps:\n      - run: pnpm install --frozen-lockfile\n      - run: |\n          multi\n")
	writeTestFile(t, filepath.Join(root, "AGENTS.md"), "# rules\n")
	writeTestFile(t, filepath.Join(root, ".cursor", "rules", "style.mdc"), "x\n")
	writeTestFile(t, filepath.Join(root, "Taskfile.yml"), "version: '3'\ntasks:\n  gen:\n    cmds: [x]\n  deploy:\n    cmds: [y]\n")

	mod := newTestModule(t, root, 0)
	res, _, _ := mod.handleProjectMap(context.Background(), nil, projectMapInput{Path: root})
	out := decodeResult[projectMapOutput](t, res)

	var cmds []string
	for _, c := range out.Commands {
		cmds = append(cmds, c.Command)
	}
	joined := strings.Join(cmds, " | ")
	for _, want := range []string{"pnpm dev", "pnpm build", "make build", "make test", "dotnet build", "mvn -q test",
		"pnpm install --frozen-lockfile", "task gen", "task deploy"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing command %q in %s", want, joined)
		}
	}
	if strings.Contains(joined, "make VERSION") || strings.Contains(joined, ".PHONY") {
		t.Errorf("variables/special targets must not be listed: %s", joined)
	}
	if cmds[0] != "pnpm dev" || cmds[1] != "pnpm build" {
		t.Errorf("dev/build scripts should come first: %v", cmds[:3])
	}

	kinds := map[string]string{}
	for _, mi := range out.Manifests.Others {
		kinds[mi.File] = mi.Summary
	}
	if kinds["pom.xml"] != "demo-api 1.2.0" || kinds["App.csproj"] != "Microsoft.NET.Sdk, net8.0, Exe" || kinds["requirements.txt"] != "2 requirement(s)" {
		t.Errorf("other manifests: %+v", out.Manifests.Others)
	}
	if strings.Join(out.AgentDocs, ",") != "AGENTS.md,.cursor/rules/style.mdc" {
		t.Errorf("agent docs: %v", out.AgentDocs)
	}
}
