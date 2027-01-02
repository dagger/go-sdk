package gogenerator

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/dagger/go-sdk/cmd/dagger-go-sdk-codegen/library"
)

// warmImports are the library packages generated module code imports. Building
// them compiles their dependencies too. A test compares what they bring in with
// what a newly generated module imports, and fails when this list no longer
// matches.
var warmImports = []string{
	library.Path,
	library.Path + "/core",
	"github.com/Khan/genqlient/graphql",
	"github.com/dagger/otel-go",
	"github.com/dagger/querybuilder",
	"github.com/vektah/gqlparser/v2/gqlerror",
	"go.opentelemetry.io/otel",
	"go.opentelemetry.io/otel/sdk/resource",
	"go.opentelemetry.io/otel/semconv/v1.43.0",
	"go.opentelemetry.io/otel/trace",
}

// WarmBuildCache compiles the library packages of a module that targets the
// dagger.io/dagger version into the Go build cache. Generations that start
// together on an empty cache would otherwise each compile them. The
// requirements and build settings are the ones generation uses, so that it
// finds these entries.
func WarmBuildCache(ctx context.Context, version string) error {
	return warmBuildCache(ctx, version, warmImports)
}

func warmBuildCache(ctx context.Context, version string, imports []string) error {
	dir, err := os.MkdirTemp("", "dagger-warm-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	if err := writeWarmModule(ctx, dir, version, imports); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", ".")
	cmd.Dir = dir
	cmd.Env = cgoDisabledEnv()
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

// writeWarmModule writes to dir a Go module that imports the packages, with the
// requirements generation gives a module that targets version.
func writeWarmModule(ctx context.Context, dir, version string, imports []string) error {
	goMod := filepath.Join(dir, "go.mod")
	if err := writeFile(goMod, []byte("module warm\n\ngo "+strings.TrimPrefix(runtime.Version(), "go")+"\n")); err != nil {
		return err
	}
	var source strings.Builder
	source.WriteString("package warm\n\nimport (\n")
	for _, path := range imports {
		fmt.Fprintf(&source, "\t_ %q\n", path)
	}
	source.WriteString(")\n")
	if err := writeFile(filepath.Join(dir, "warm.go"), []byte(source.String())); err != nil {
		return err
	}
	if err := library.Pin(goMod, version, true); err != nil {
		return err
	}
	if err := pinGeneratedTelemetry(goMod); err != nil {
		return err
	}
	return goModTidy(ctx, dir)
}
