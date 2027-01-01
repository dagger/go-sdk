package gogenerator

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagger/go-sdk/cmd/dagger-go-sdk-codegen/library"
)

// The warm step compiles the packages a newly generated module imports, at the
// same versions: one it misses is compiled by every module that generates at
// once, and one it adds is compiled for nothing.
func TestWarmImportsMatchANewModule(t *testing.T) {
	versions, err := os.ReadFile("../../../versions.toml")
	require.NoError(t, err)
	release := func(name string) string {
		match := regexp.MustCompile(`(?m)^` + name + `\s*=\s*"([^"]*)"`).FindSubmatch(versions)
		require.NotNil(t, match, "versions.toml has no "+name)
		return string(match[1])
	}
	// v1.0.1 is the release after the SDK's, which a scope can already pin.
	targets := []string{release("sourcesFloor"), release("defaultTarget"), "v1.0.1"}
	slices.Sort(targets)

	schema := moduleContextSchema(t)
	starter, err := filepath.Abs("../../../templates/default")
	require.NoError(t, err)
	for _, target := range slices.Compact(targets) {
		t.Run(target, func(t *testing.T) {
			root := t.TempDir()
			render := exec.CommandContext(t.Context(), "go", "run", ".",
				"--importable-package", "--standalone-go-module",
				"--unified-clients=true", "--global-client=false",
				"hello-world", starter, root)
			render.Dir = filepath.Join("..", "..", "render-template")
			out, err := render.CombinedOutput()
			require.NoError(t, err, string(out))
			require.NoError(t, Generate(t.Context(), GenerateConfig{
				ModuleRoot: root, ModuleName: "hello-world", SchemaPath: schema,
				SchemaVersion: target, DaggerVersion: target, TargetVersion: target,
				UnifiedClient: true, DaggerGo: true, GoImage: "golang:1.27-alpine",
			}))

			warm := t.TempDir()
			require.NoError(t, writeWarmModule(t.Context(), warm, target, warmImports))
			require.Equal(t, importedModulePackages(t, root), importedModulePackages(t, warm))
		})
	}
}

// importedModulePackages lists, with their versions, the packages from other
// modules that the module at dir builds.
func importedModulePackages(t *testing.T, dir string) []string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps",
		"-f", "{{if .Module}}{{if not .Module.Main}}{{.ImportPath}} {{if .Module.Replace}}{{.Module.Replace.Version}}{{else}}{{.Module.Version}}{{end}}{{end}}{{end}}",
		"./...")
	cmd.Dir = dir
	cmd.Env = cgoDisabledEnv()
	out, err := cmd.Output()
	var stderr string
	if exit, ok := err.(*exec.ExitError); ok {
		stderr = string(exit.Stderr)
	}
	require.NoError(t, err, stderr)
	packages := strings.Split(strings.TrimSpace(string(out)), "\n")
	slices.Sort(packages)
	return slices.Compact(packages)
}

// A warm build that cannot run says why in go's words, which the warm step
// leaves in its log.
func TestWarmBuildCacheReportsGoError(t *testing.T) {
	err := warmBuildCache(t.Context(), "v1.0.0", []string{library.Path + "/nosuchpackage"})
	require.ErrorContains(t, err, "nosuchpackage")
}
