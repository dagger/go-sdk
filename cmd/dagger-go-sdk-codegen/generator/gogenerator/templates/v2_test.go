package templates

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	. "github.com/dave/jennifer/jen" //nolint:staticcheck
	"github.com/stretchr/testify/require"

	"github.com/dagger/go-sdk/cmd/dagger-go-sdk-codegen/identifiers"
	"github.com/dagger/go-sdk/cmd/dagger-go-sdk-codegen/introspection"
)

func TestDeveloperArgEncoding(t *testing.T) {
	tests := map[string]struct {
		typeSpec ParsedType
		want     string
	}{
		"string": {
			typeSpec: &parsedPrimitiveType{goType: types.Typ[types.String]},
			want:     "string",
		},
		"boolean": {
			typeSpec: &parsedPrimitiveType{goType: types.Typ[types.Bool]},
			want:     "json",
		},
		"enum": {
			typeSpec: &parsedEnumTypeReference{},
			want:     "string",
		},
		"core object ID": {
			typeSpec: &parsedObjectTypeReference{},
			want:     "string",
		},
		"module object": {
			typeSpec: &parsedObjectTypeReference{moduleName: "hello"},
			want:     "json",
		},
		"list": {
			typeSpec: &parsedSliceType{},
			want:     "json",
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, test.want, developerArgEncoding(test.typeSpec))
		})
	}
}

func TestEntrypointContractSurface(t *testing.T) {
	source, err := (&v2Module{}).renderEntrypointSource("hello", "modules/hello", "golang:1.26-alpine")
	require.NoError(t, err)

	text := string(source)
	require.Contains(t, text, "type Entrypoint implements ModuleEntrypoint")
	require.Contains(t, text, "receiverType: String!")
	require.NotContains(t, text, "pub main(")
	require.Contains(t, text, "pub sources(workspace: Workspace!): Directory!")
	require.Contains(t, text, "pub types: [TypeDef!]!")
	require.Contains(t, text, "  pub prebuild: File! {\n    dispatch\n  }")
	require.NotContains(t, text, "withPlatform")
	require.Contains(t, text, `.withWorkdir("/workspace/" + currentModule.sourceSubpath)`)
	require.Contains(t, text, "fnArgs: JSON!,")
	require.Contains(t, text, "fnArgs: fnArgs,")
	require.Contains(t, text, "(result :: JSON!)")
	require.NotContains(t, text, "FunctionCallArgValue")
}

// The entrypoint gives the engine the module's description, its package's doc
// comment, from its description member, and declares no member without one.
func TestEntrypointDeclaresModuleDescription(t *testing.T) {
	source, err := (&v2Module{description: "Greets.\n\nWith \"quotes\".\n"}).renderEntrypointSource("hello", ".", "golang:1.26-alpine")
	require.NoError(t, err)
	require.Contains(t, string(source), "  pub description: String! {\n    \"Greets.\\n\\nWith \\\"quotes\\\".\"\n  }\n")

	source, err = (&v2Module{}).renderEntrypointSource("hello", ".", "golang:1.26-alpine")
	require.NoError(t, err)
	require.NotContains(t, string(source), "description: String!")
}

// The entrypoint builds and runs the module in the images it's given, which
// the SDK pins by digest, and runs it in alpine without one.
func TestEntrypointImages(t *testing.T) {
	const goImage = "docker.io/library/golang:1.26.1-alpine@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	const runtimeImage = "docker.io/library/alpine:3.22@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	source, err := (&v2Module{runtimeImage: runtimeImage}).renderEntrypointSource("hello", ".", goImage)
	require.NoError(t, err)
	text := string(source)
	require.Contains(t, text, `.from("`+goImage+`")`)
	require.Contains(t, text, `.from("`+runtimeImage+`")`)
	require.NotContains(t, text, `.from("alpine:3.22")`)

	source, err = (&v2Module{}).renderEntrypointSource("hello", ".", goImage)
	require.NoError(t, err)
	require.Contains(t, string(source), `.from("alpine:3.22")`)
}

// With daggerGo, the entrypoint builds the module's process with dagger/go,
// by its package's workspace directory, instead of a go build of its own.
func TestEntrypointDaggerGoDispatch(t *testing.T) {
	source, err := (&v2Module{daggerGo: true}).renderEntrypointSource("hello", ".", "golang:1.26-alpine", "main")
	require.NoError(t, err)
	text := string(source)
	require.Contains(t, text, "let ws = currentModule.contextDirectory.asWorkspace")
	require.Contains(t, text, "let root = src\n")
	require.Contains(t, text, "let pkg = src\n")
	require.Contains(t, text, "go.module(ws, path: root, findUp: false).packages(ws).get(pkg).binary(ws)")
	require.NotContains(t, text, "go build -o /tmp/dispatch")
	require.NotContains(t, text, "go-sdk-v2-build")

	source, err = (&v2Module{daggerGo: true}).renderEntrypointSource("hello", "modules/hello", "golang:1.26-alpine")
	require.NoError(t, err)
	text = string(source)
	require.Contains(t, text, `let root = if (src == "modules/hello") { "." } else { src.trimSuffix("/modules/hello") }`)
	require.Contains(t, text, `let pkg = if (src == ".") { "cmd/hello-dispatch" } else { src + "/cmd/hello-dispatch" }`)
}

// A module whose manifest names a subdirectory for its Go code builds and
// runs that subdirectory, with either build.
func TestEntrypointCodeSubdirectory(t *testing.T) {
	source, err := (&v2Module{daggerGo: true, codeDir: "runtime"}).renderEntrypointSource("hello", ".", "golang:1.26-alpine", "main")
	require.NoError(t, err)
	text := string(source)
	require.Contains(t, text, "  let codeSubpath: String! {\n    let src = currentModule.sourceSubpath\n    if (src == \".\") { \"runtime\" } else { src + \"/runtime\" }\n  }\n")
	require.Contains(t, text, "    let src = codeSubpath\n    let root = src\n    let pkg = src\n")
	require.Contains(t, text, `.withWorkdir("/workspace/" + codeSubpath)`)
	require.NotContains(t, text, `.withWorkdir("/workspace/" + currentModule.sourceSubpath)`)

	source, err = (&v2Module{codeDir: "runtime"}).renderEntrypointSource("hello", ".", "golang:1.26-alpine", "main")
	require.NoError(t, err)
	text = string(source)
	require.Contains(t, text, "go build -o /tmp/dispatch .")
	require.Contains(t, text, `.withWorkdir("/workspace/" + codeSubpath)`)
	require.NotContains(t, text, "currentModule.sourceSubpath)")

	source, err = (&v2Module{daggerGo: true, codeDir: "."}).renderEntrypointSource("hello", ".", "golang:1.26-alpine", "main")
	require.NoError(t, err)
	require.NotContains(t, string(source), "codeSubpath")
}

// Without dagger/go, the entrypoint builds the module's process with go build
// in one exec, which the engine caches by its inputs, and mounts Go cache
// volumes around it when asked to: go-sdk.dang asks for every module whose
// process is built without dagger/go.
func TestEntrypointGoBuildCacheVolumes(t *testing.T) {
	source, err := (&v2Module{}).renderEntrypointSource("hello", ".", "golang:1.26-alpine", "main")
	require.NoError(t, err)
	text := string(source)
	require.Contains(t, text, "go build -o /tmp/dispatch .")
	require.NotContains(t, text, "withMountedCache")
	require.NotContains(t, text, "cacheVolume(")

	source, err = (&v2Module{goCacheVolumes: true}).renderEntrypointSource("hello", ".", "golang:1.26-alpine", "main")
	require.NoError(t, err)
	text = string(source)
	require.Contains(t, text, "go build -o /tmp/dispatch .")
	require.Contains(t, text, `.withMountedCache("/go/pkg/mod", cacheVolume("go-sdk-v2-mod"))`)
	require.Contains(t, text, `.withMountedCache("/root/.cache/go-build", cacheVolume("go-sdk-v2-build"))`)
}

// The go build dispatch tells the author to generate again when the build
// misses a package that the module's sources leave out.
func TestGoBuildDispatchHintsGenerateOnMissingPackage(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n\ngo 1.21\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nimport _ \"example.com/lib/words\"\n\nfunc main() {}\n"), 0o600))
	var b bytes.Buffer
	writeGoBuildDispatch(&b, "golang:1.26-alpine", `"."`, ".", false, false)
	_, quoted, ok := strings.Cut(b.String(), `.withExec(["sh", "-c", `)
	require.True(t, ok)
	quoted, _, _ = strings.Cut(quoted, "])\n")
	script, err := strconv.Unquote(quoted)
	require.NoError(t, err)
	// The script writes under /tmp in its container; here it writes into dir,
	// its working directory, with paths the shell doesn't split.
	build := exec.CommandContext(t.Context(), "sh", "-c", strings.ReplaceAll(script, "/tmp/", "./"))
	build.Dir = dir
	build.Env = append(os.Environ(), "GOPROXY=off", "GOFLAGS=", "GOWORK=off")
	out, err := build.CombinedOutput()
	require.Error(t, err, string(out))
	require.Contains(t, string(out), "no required module provides package example.com/lib/words")
	require.Contains(t, string(out), "run dagger generate")
	require.FileExists(t, filepath.Join(dir, "build.log"))
}

func TestEntrypointWithoutOutsideFilesReturnsItsOwnDirectory(t *testing.T) {
	source, err := (&v2Module{}).renderEntrypointSource("hello-world", ".", "golang:1.26-alpine")
	require.NoError(t, err)
	text := string(source)
	require.Contains(t, text, `  pub sources(workspace: Workspace!): Directory! {
    directory
      .withDirectory(workspace.cwd, workspace.directory(".", exclude: ["**/.git"], gitignore: true))
  }`)
	require.NotContains(t, text, "workspace.findUp")
	require.Contains(t, text, "callDigest: String,")
	require.Contains(t, text, `.withEnvVariable("DAGGER_MODULE_CALL_DIGEST", callDigest ?? "")`)
	require.Contains(t, text, `.file("/dagger/result.json")`)
}

// A module with files outside its directory differs from one without only in
// what sources returns.
func TestEntrypointShapeIsUniform(t *testing.T) {
	render := func(mod *v2Module) (rest, sources string) {
		source, err := mod.renderEntrypointSource("hello-world", ".", "golang:1.26.1-alpine", "hello_world")
		require.NoError(t, err)
		text := string(source)
		start, end := strings.Index(text, "  pub sources("), strings.Index(text, "  let dispatch:")
		require.Positive(t, start)
		require.Greater(t, end, start)
		return text[:start] + text[end:], text[start:end]
	}
	plainRest, plainSources := render(entrypointFixture())
	outsideRest, outsideSources := render(sourcesFixture())
	require.Equal(t, plainRest, outsideRest)
	require.NotEqual(t, plainSources, outsideSources)
	require.NotContains(t, plainRest, "workspace:")
}

// The entrypoint declares the targeted release to the module's process, next
// to the call digest, and declares nothing without one.
func TestEntrypointDeclaresClientVersion(t *testing.T) {
	source, err := (&v2Module{targetVersion: "v1.0.0-beta.21"}).renderEntrypointSource("hello", ".", "golang:1.26-alpine")
	require.NoError(t, err)
	require.Contains(t, string(source), "      .withEnvVariable(\"DAGGER_MODULE_CALL_DIGEST\", callDigest ?? \"\")\n      .withEnvVariable(\"DAGGER_CLIENT_VERSION\", \"v1.0.0-beta.21\")\n      .withExec(\n")
	require.NotContains(t, string(source), "targetVersion")

	source, err = (&v2Module{}).renderEntrypointSource("hello", ".", "golang:1.26-alpine")
	require.NoError(t, err)
	require.Contains(t, string(source), "      .withEnvVariable(\"DAGGER_MODULE_CALL_DIGEST\", callDigest ?? \"\")\n      .withExec(\n")
	require.NotContains(t, string(source), "DAGGER_CLIENT_VERSION")
}

func TestDispatchSourceDecodesArgumentObject(t *testing.T) {
	source, err := (&v2Module{}).renderDispatchSource("hello", "example.com/hello")
	require.NoError(t, err)

	text := string(source)
	require.Contains(t, text, "FnArgs        json.RawMessage `json:\"fnArgs\"`")
	require.Contains(t, text, `jsonValue("fnArgs", req.FnArgs)`)
	require.NotContains(t, text, "callArg")
}

func TestDangFunctionDefaultValueIsJSONText(t *testing.T) {
	source, err := renderDangFunction(&funcTypeSpec{
		name: "Build",
		argSpecs: []paramSpec{{
			name:            "image",
			typeSpec:        &parsedPrimitiveType{goType: types.Typ[types.String]},
			defaultValue:    "alpine:3.21",
			hasDefaultValue: true,
		}},
	}, false)
	require.NoError(t, err)
	require.Contains(t, source, `defaultValue: ("\"alpine:3.21\"" :: Dagger.JSON!)`)
	require.NotContains(t, source, "JSON.decode")
}

// From identifierCasingFloor on, the view names FunctionCachePolicy's
// members by their values, and earlier views by their old names; no view
// has both, so the entrypoint must use the one its target's view serves.
func TestDangFunctionCachePolicyFollowsTargetCasing(t *testing.T) {
	for _, c := range []struct {
		target, never, session, ttl string
	}{
		{"v1.0.0-beta.24", "FunctionCachePolicy.Never)", "FunctionCachePolicy.PerSession)", "FunctionCachePolicy.Default, timeToLive:"},
		{"v1.0.0-beta.26", "FunctionCachePolicy.NEVER)", "FunctionCachePolicy.PER_SESSION)", "FunctionCachePolicy.DEFAULT, timeToLive:"},
	} {
		cased := (&v2Module{targetVersion: c.target}).casesIdentifiers()
		for policy, want := range map[string]string{"never": c.never, "session": c.session, "1h": c.ttl} {
			source, err := renderDangFunction(&funcTypeSpec{name: "Get", cachePolicy: policy}, cased)
			require.NoError(t, err)
			require.Contains(t, source, ".withCachePolicy("+want, "%s %s", c.target, policy)
		}
	}
}

func TestDispatchForObjectWithoutFunctions(t *testing.T) {
	source := v2InvokeSrc(map[string][]Code{}, []*parsedObjectType{{name: "Empty"}})
	_, err := parser.ParseFile(token.NewFileSet(), "dispatch.go", "package empty\n\n"+source, 0)
	require.NoError(t, err)
	require.Contains(t, source, `return &Empty{}, nil`)
	require.Contains(t, source, `fmt.Errorf("unknown function %s", fnName)`)
}

func TestEntrypointExposesDefaultConstructor(t *testing.T) {
	mod := &v2Module{
		namer:   moduleNamer{names: identifiers.ModuleNames{Main: "HelloWorld"}},
		objects: []*parsedObjectType{{name: "HelloWorld"}, {name: "Item"}},
	}
	source, err := mod.renderEntrypointSource("hello-world", ".", "golang:1.26-alpine")
	require.NoError(t, err)
	require.Contains(t, string(source), `.withConstructor(function("", typeDef.withObject("HelloWorld")))`)
	require.Equal(t, 1, strings.Count(string(source), ".withConstructor("))
}

// Generation refuses a collection the engine would refuse at load.
func TestDangObjectRefusesIncompleteCollection(t *testing.T) {
	str := &parsedPrimitiveType{goType: types.Typ[types.String]}
	keys := &fieldSpec{name: "Names", isCollectionKeys: true, typeSpec: &parsedSliceType{underlying: str}}
	lookup := func(marked bool, args ...string) *funcTypeSpec {
		fn := &funcTypeSpec{name: "Lookup", isCollectionGet: marked, returnSpec: str, argSpecs: []paramSpec{{name: "ctx", isContext: true}}}
		for _, arg := range args {
			fn.argSpecs = append(fn.argSpecs, paramSpec{name: arg, typeSpec: str})
		}
		return fn
	}
	collection := func(fields []*fieldSpec, methods ...*funcTypeSpec) *parsedObjectType {
		return &parsedObjectType{name: "Items", isCollection: true, fields: fields, methods: methods}
	}
	_, err := renderDangObject(collection([]*fieldSpec{keys}, lookup(true, "name")), false)
	require.NoError(t, err)
	_, err = renderDangObject(collection([]*fieldSpec{keys}, lookup(false, "name")), false)
	require.EqualError(t, err, `collection "Items" requires a stored keys field and a get function`)
	_, err = renderDangObject(collection(nil, lookup(true, "name")), false)
	require.EqualError(t, err, `collection "Items" requires a stored keys field and a get function`)
	_, err = renderDangObject(collection([]*fieldSpec{keys}, lookup(true, "name", "other")), false)
	require.EqualError(t, err, `collection "Items" get function requires one argument`)
}

// buildDispatchCommand builds the dispatch command of a module whose
// DaggerDispatch is the fixture, and returns the binary's path.
func buildDispatchCommand(t *testing.T, packageName, fixture string) string {
	t.Helper()
	return buildModuleDispatchCommand(t, &v2Module{}, packageName, fixture, nil)
}

// buildModuleDispatchCommand builds mod's dispatch command, with the fixture's
// DaggerDispatch and the other files at their paths in the module.
func buildModuleDispatchCommand(t *testing.T, mod *v2Module, packageName, fixture string, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/hello\n\ngo 1.26\n\nrequire github.com/dagger/otel-go v1.47.1-0.20261124213443-e79f0e10530f\n"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "module.go"), []byte("package "+packageName+"\n"+fixture), 0644))
	for name, contents := range files {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(contents), 0644))
	}
	generated, err := mod.renderDispatchSource("hello", "example.com/hello", packageName)
	require.NoError(t, err)
	dir := root
	target := "."
	if packageName != "main" {
		dir = filepath.Join(root, "cmd", "hello-dispatch")
		target = "./cmd/hello-dispatch"
	}
	require.NoError(t, os.MkdirAll(dir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "dispatch.go"), generated, 0644))
	tidy := exec.CommandContext(t.Context(), "go", "mod", "tidy")
	tidy.Dir = root
	out, err := tidy.CombinedOutput()
	require.NoError(t, err, string(out))
	binary := filepath.Join(root, "dispatch")
	build := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=false", "-o", binary, target)
	build.Dir = root
	out, err = build.CombinedOutput()
	require.NoError(t, err, string(out))
	return binary
}

func TestDispatchCommandSeparatesLogsFromResult(t *testing.T) {
	for _, packageName := range []string{"main", "hello"} {
		t.Run(packageName, func(t *testing.T) {
			binary := buildDispatchCommand(t, packageName, `
import("context";"fmt")
func DaggerDispatch(context.Context, []byte, string, string, map[string][]byte) (any, error) {
 fmt.Println("a user log")
 return map[string]bool{"ok": true}, nil
}
`)
			resultPath := filepath.Join(t.TempDir(), "output", "result.json")
			call := exec.CommandContext(t.Context(), binary, "engine-call", resultPath)
			call.Stdin = strings.NewReader(`{"receiverType":"Hello","fnName":"hi","fnArgs":{}}`)
			out, err := call.CombinedOutput()
			require.NoError(t, err, string(out))
			require.Equal(t, "a user log\n", string(out))
			result, err := os.ReadFile(resultPath)
			require.NoError(t, err)
			require.JSONEq(t, `{"ok":true}`, string(result))
		})
	}
}

func TestDispatchCommandContinuesEngineTrace(t *testing.T) {
	binary := buildDispatchCommand(t, "main", `
import("context";"go.opentelemetry.io/otel/trace")
func DaggerDispatch(ctx context.Context, _ []byte, _, _ string, _ map[string][]byte) (any, error) {
 return trace.SpanContextFromContext(ctx).TraceID().String(), nil
}
`)
	call := exec.CommandContext(t.Context(), binary, "engine-call")
	call.Env = append(os.Environ(), "TRACEPARENT=00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	call.Stdin = strings.NewReader(`{"receiverType":"Hello","fnName":"hi","fnArgs":{}}`)
	out, err := call.Output()
	require.NoError(t, err)
	require.JSONEq(t, `"4bf92f3577b34da6a3ce929d0e0e4736"`, string(out))
}

// The entrypoint reads only the last 100 KiB of a failed dispatcher's
// stderr, and the function may have written to it.
func TestDispatchCommandReportsTheErrorLast(t *testing.T) {
	binary := buildDispatchCommand(t, "main", `
import("context";"errors";"fmt";"os";"strings")
func DaggerDispatch(_ context.Context, _ []byte, _, fnName string, _ map[string][]byte) (any, error) {
 fmt.Fprint(os.Stderr, strings.Repeat("a user log line\n", 10000))
 if fnName == "huge" { return nil, errors.New("abc" + strings.Repeat("\u00e9\x01<", 20000)) }
 return nil, errors.New("leaf failed:\n boom")
}
`)
	reported := func(fnName string) (string, string) {
		var stderr strings.Builder
		call := exec.CommandContext(t.Context(), binary, "engine-call", filepath.Join(t.TempDir(), "result.json"))
		call.Stdin = strings.NewReader(`{"receiverType":"Hello","fnName":"` + fnName + `","fnArgs":{}}`)
		call.Stderr = &stderr
		var exitErr *exec.ExitError
		require.ErrorAs(t, call.Run(), &exitErr)
		require.Equal(t, 2, exitErr.ExitCode())
		lines := strings.Split(strings.TrimRight(stderr.String(), "\n"), "\n")
		last := lines[len(lines)-1]
		require.True(t, strings.HasPrefix(last, functionErrorMarker), last)
		var text string
		require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(last, functionErrorMarker)), &text))
		return last, text
	}
	_, text := reported("fail")
	require.Equal(t, "leaf failed:\n boom", text)

	last, text := reported("huge")
	require.Less(t, len(last), 100<<10)
	require.True(t, utf8.ValidString(text))
	require.True(t, strings.HasSuffix(text, "..."))
	require.True(t, strings.HasPrefix("abc"+strings.Repeat("\u00e9\x01<", 20000), strings.TrimSuffix(text, "...")))
}

// An engine that names a file for the function's error (functionErrorPathEnv)
// gets it there, whatever the module targets: the message in full, origin
// and all, and the GraphQL error's extensions as they are. Nothing else is
// printed, the function's own output aside. Without a file it can write, the
// dispatcher reports the error on stderr, as for an older engine.
func TestDispatchCommandWritesTheErrorFile(t *testing.T) {
	for _, target := range []string{"", errorValuesFloor} {
		for _, packageName := range []string{"main", "hello"} {
			t.Run(packageName+target, func(t *testing.T) {
				binary := buildModuleDispatchCommand(t, &v2Module{targetVersion: target}, packageName, `
import("context";"errors";"fmt";"os";"strings";"github.com/vektah/gqlparser/v2/gqlerror")
func DaggerDispatch(_ context.Context, _ []byte, _, fnName string, _ map[string][]byte) (any, error) {
 fmt.Fprintln(os.Stderr, "a user log line")
 failed := &gqlerror.Error{Message: "exit code: 1 [traceparent:0123456789abcdef0123456789abcdef-0123456789abcdef]", Extensions: map[string]any{"stderr": "<boom>", "_type": "EXEC_ERROR", "exitCode": 1, "cmd": []any{"false"}}}
 switch fnName {
 case "plain": return nil, errors.New("plain failure")
 case "several": return nil, gqlerror.List{failed, failed}
 case "huge": return nil, fmt.Errorf("wrapped %s: %w", strings.Repeat("m", 2<<20), &gqlerror.Error{Message: "exit code: 2 [traceparent:0123456789abcdef0123456789abcdef-0123456789abcdef]", Extensions: map[string]any{"exitCode": 2, "stderr": strings.Repeat("x\u00e9\x01", 1<<20) + "the end"}})
 }
 return nil, fmt.Errorf("run the tests: %w", gqlerror.List{failed})
}
`, nil)
				reported := func(fnName, path string) (string, string) {
					var stderr strings.Builder
					call := exec.CommandContext(t.Context(), binary, "engine-call", filepath.Join(t.TempDir(), "result.json"))
					call.Env = append(os.Environ(), functionErrorPathEnv+"="+path)
					call.Stdin = strings.NewReader(`{"receiverType":"Hello","fnName":"` + fnName + `","fnArgs":{}}`)
					call.Stderr = &stderr
					var exitErr *exec.ExitError
					require.ErrorAs(t, call.Run(), &exitErr)
					require.Equal(t, 2, exitErr.ExitCode())
					report, err := os.ReadFile(path)
					if errors.Is(err, os.ErrNotExist) {
						return stderr.String(), ""
					}
					require.NoError(t, err)
					return stderr.String(), string(report)
				}
				path := filepath.Join(t.TempDir(), "error.json")

				stderr, report := reported("exec", path)
				require.Equal(t, "a user log line\n", stderr)
				require.JSONEq(t, `{"message":"run the tests: input: exit code: 1 [traceparent:0123456789abcdef0123456789abcdef-0123456789abcdef]","values":{"_type":"EXEC_ERROR","cmd":["false"],"exitCode":1,"stderr":"<boom>"}}`, report)
				require.NotContains(t, report, `\u003c`)

				stderr, report = reported("plain", path)
				require.Equal(t, "a user log line\n", stderr)
				require.JSONEq(t, `{"message":"plain failure","values":{}}`, report)

				_, report = reported("several", path)
				require.Contains(t, report, `"values":{}`)

				stderr, report = reported("huge", path)
				require.Equal(t, "a user log line\n", stderr)
				require.LessOrEqual(t, len(report), 1<<20)
				var huge struct {
					Message string
					Values  map[string]any
				}
				require.NoError(t, json.Unmarshal([]byte(report), &huge))
				require.True(t, strings.HasPrefix(huge.Message, "wrapped mmm"), huge.Message[:20])
				require.True(t, strings.HasSuffix(huge.Message, "... [traceparent:0123456789abcdef0123456789abcdef-0123456789abcdef]"), huge.Message[len(huge.Message)-80:])
				require.Equal(t, float64(2), huge.Values["exitCode"])
				require.True(t, strings.HasSuffix(huge.Values["stderr"].(string), "the end"))
				require.True(t, utf8.ValidString(huge.Values["stderr"].(string)))

				// A file the dispatcher can't write is no report.
				stderr, report = reported("plain", filepath.Join(t.TempDir(), "missing", "error.json"))
				require.Empty(t, report)
				require.Contains(t, stderr, functionErrorMarker+`"plain failure"`)
			})
		}
	}
}

// An exec error that carries the error the dispatcher wrote to the engine's
// file (its functionError extension) is raised as it is, so the engine fails
// the call with that error; any other, such as an older engine's, or one
// whose dispatcher couldn't write the file and printed the markers instead,
// reaches the entrypoint's marker parsing.
func TestEntrypointRaisesTheModuleProcessErrorAsItIs(t *testing.T) {
	for _, target := range []string{"", identifierCasingFloor, errorValuesFloor} {
		source, err := (&v2Module{targetVersion: target}).renderEntrypointSource("hello", ".", "golang:1.26-alpine")
		require.NoError(t, err)
		text := string(source)
		guard := "    let reported = ((JSON.decode(err.extensions) :: {{functionError: {{message: String, id: String}}}}).functionError != null) rescue false\n    if (reported) {\n      raise err\n    }\n"
		require.Contains(t, text, "  let raiseFunctionError(err: GraphQLError!): String! {\n"+guard+"    let marker = ")
	}
}

// entrypointFixture covers each part of the entrypoint that varies with the
// module: functions with every cache pragma, an implicit constructor, a
// second object, and an enum.
func entrypointFixture() *v2Module {
	str := &parsedPrimitiveType{goType: types.Typ[types.String]}
	fn := func(file, name, cachePolicy string, line int) *funcTypeSpec {
		return &funcTypeSpec{
			name:        name,
			cachePolicy: cachePolicy,
			returnSpec:  str,
			sourceMap:   &sourceMap{filename: file, line: line, column: 1},
		}
	}
	return &v2Module{
		targetVersion: "v1.0.0-beta.20",
		namer:         moduleNamer{names: identifiers.ModuleNames{Main: "HelloWorld"}},
		objects: []*parsedObjectType{
			{
				name:      "HelloWorld",
				doc:       "Greets.",
				sourceMap: &sourceMap{filename: "main.go", line: 3, column: 6},
				methods: []*funcTypeSpec{
					fn("main.go", "Hello", "", 5),
					fn("main.go", "Fresh", "never", 8),
					fn("main.go", "Session", "session", 11),
					fn("main.go", "Hourly", "1h", 14),
				},
			},
			{
				name:      "Item",
				sourceMap: &sourceMap{filename: "item.go", line: 3, column: 6},
				methods:   []*funcTypeSpec{fn("item.go", "Name", "", 5)},
			},
		},
		enums: []*parsedEnumType{{
			name:      "Status",
			sourceMap: &sourceMap{filename: "main.go", line: 17, column: 6},
			values:    []*parsedEnumMember{{name: "READY", value: "ready"}},
		}},
	}
}

func TestEntrypointSourceGolden(t *testing.T) {
	source, err := entrypointFixture().renderEntrypointSource("hello-world", ".", "golang:1.26.1-alpine", "hello_world")
	require.NoError(t, err)
	got := string(source)
	require.Equal(t, updateAndGetFixture(t, "testdata/entrypoint.golden", got), got)
}

func sourcesFixture() *v2Module {
	mod := entrypointFixture()
	mod.sources = &EntrypointSources{Anchor: "..", Include: []string{"lib/go.mod", "lib/greet/*.go", "lib/greet/greeting.txt"}}
	return mod
}

func TestEntrypointSourcesGolden(t *testing.T) {
	source, err := sourcesFixture().renderEntrypointSource("hello-world", ".", "golang:1.26.1-alpine", "hello_world")
	require.NoError(t, err)
	got := string(source)
	require.Equal(t, updateAndGetFixture(t, "testdata/entrypoint_sources.golden", got), got)
}

func TestEntrypointSourcesAnchor(t *testing.T) {
	mod := entrypointFixture()
	mod.sources = &EntrypointSources{Anchor: "../../..", Include: []string{"go.mod", "greet/*.go"}}
	source, err := mod.renderEntrypointSource("deep", ".", "golang:1.26.1-alpine", "deep")
	require.NoError(t, err)
	require.Contains(t, string(source), `.withDirectory(workspace.cwd + "/../../..", workspace.directory("../../..",
        include: ["go.mod", "greet/*.go"],`)
}

// The engine loads a module that mentions resources through its resources
// path, which v1.0.0-beta.17 has.
func TestEntrypointSourcesAvoidsResources(t *testing.T) {
	for _, mod := range []*v2Module{entrypointFixture(), sourcesFixture()} {
		source, err := mod.renderEntrypointSource("hello-world", ".", "golang:1.26.1-alpine", "hello_world")
		require.NoError(t, err)
		require.NotContains(t, string(source), "resources")
	}
}

// The manifest's include roots each pattern at the anchor, relative to the
// module directory, then excludes every test file outside the module, embedded
// directories' too, and keeps the module's own: what sources returns. A module
// that reads nothing outside gets an empty list.
func TestManifestInclude(t *testing.T) {
	require.Equal(t, []string{}, ManifestInclude(nil))
	require.Equal(t, []string{}, ManifestInclude(&EntrypointSources{Anchor: ".."}))
	require.Equal(t, []string{
		"../lib/go.mod",
		"../lib/greet/*.go",
		"../lib/greet/templates",
		"!../**/*_test.go",
		"**/*_test.go",
	}, ManifestInclude(&EntrypointSources{Anchor: "..", Include: []string{"lib/go.mod", "lib/greet/*.go", "lib/greet/templates"}}))
	require.Equal(t, []string{
		"../../../go.mod",
		"../../../greet/*.go",
		"!../../../**/*_test.go",
		"**/*_test.go",
	}, ManifestInclude(&EntrypointSources{Anchor: "../../..", Include: []string{"go.mod", "greet/*.go"}}))
}

func TestExposesModuleContext(t *testing.T) {
	schema := func(fields ...string) *introspection.Schema {
		currentModule := &introspection.Type{Name: "CurrentModule"}
		for _, name := range fields {
			currentModule.Fields = append(currentModule.Fields, &introspection.Field{Name: name})
		}
		return &introspection.Schema{Types: introspection.Types{{Name: "Query"}, currentModule}}
	}
	require.True(t, exposesModuleContext(schema("source", "contextDirectory", "sourceSubpath")))
	require.False(t, exposesModuleContext(schema("source", "contextDirectory")))
	require.False(t, exposesModuleContext(schema("source", "sourceSubpath")))
	require.False(t, exposesModuleContext(&introspection.Schema{Types: introspection.Types{{Name: "Query"}}}))
}

func TestSdkFloorIsTheSourcesFloor(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "versions.toml"))
	require.NoError(t, err)
	match := regexp.MustCompile(`(?m)^sourcesFloor\s*=\s*"([^"]*)"`).FindSubmatch(data)
	require.NotNil(t, match, "sourcesFloor not found in versions.toml")
	require.Equal(t, sourcesFloor, string(match[1]))
}

// runtimeImageMember is the member that declares the image a module's calls
// run in, for its fixtures' default runtime image.
const runtimeImageMember = "  pub runtimeImage(platform: Platform): Container! {\n    container(platform: platform ?? defaultPlatform).from(\"alpine:3.22\")\n  }"

// A module of any target declares the image its calls run in, for the
// engine's platform or one it is given, as the one place it names it, and
// its calls start from it.
func TestEntrypointDeclaresRuntimeImage(t *testing.T) {
	for _, target := range []string{"", "v1.0.0-beta.18", "v1.0.0-beta.24", platformFloor} {
		for _, daggerGo := range []bool{false, true} {
			source, err := (&v2Module{daggerGo: daggerGo, targetVersion: target}).renderEntrypointSource("hello", ".", "golang:1.26-alpine", "main")
			require.NoError(t, err)
			text := string(source)
			require.Contains(t, text, runtimeImageMember)
			require.Contains(t, text, "    let result = runtimeImage(defaultPlatform)\n      .withFile(")
			require.Equal(t, 1, strings.Count(text, "alpine:3.22"), "the calls' image is named once, by runtimeImage")
		}
	}
}

// A module that targets platformFloor or later builds its process for a
// platform it is given and declares the binary for it, so that an engine
// image of another platform can ship it; its prebuild takes the platform.
func TestEntrypointDeclaresPlatformFromFloor(t *testing.T) {
	for _, daggerGo := range []bool{false, true} {
		older, err := (&v2Module{daggerGo: daggerGo, targetVersion: "v1.0.0-beta.24"}).renderEntrypointSource("hello", ".", "golang:1.26-alpine", "main")
		require.NoError(t, err)
		require.Contains(t, string(older), "  pub prebuild: File! {\n    dispatch\n  }")
		// Only the runtime image takes a platform below the floor.
		require.NotContains(t, strings.ReplaceAll(string(older), runtimeImageMember, ""), "platform")

		source, err := (&v2Module{daggerGo: daggerGo, targetVersion: platformFloor}).renderEntrypointSource("hello", ".", "golang:1.26-alpine", "main")
		require.NoError(t, err)
		text := string(source)
		require.Contains(t, text, "  let dispatch(platform: Platform!): File! {\n")
		require.Contains(t, text, "  pub prebuild(platform: Platform): File! {\n    dispatch(platform ?? defaultPlatform)\n  }")
		require.Contains(t, text, "    let binary = dispatch(defaultPlatform).sync\n")
		if daggerGo {
			require.Contains(t, text, ".platforms.get(`${platform}`.split(\"/\").takeFirst(2).join(\"/\")).binary(ws)")
		} else {
			require.Contains(t, text, `.withEnvVariable("GOARCH", target.takeFirst(2).takeLast(1).join(""))`)
			require.Contains(t, text, "      .directory(\"/tmp/dispatch\")\n      .withPlatform(platform: platform)\n      .file(\"dispatch\")\n")
		}
	}
}

// From errorValuesFloor on, a failed function's dispatcher reports, last,
// the engine's error as the Go runtime returned it: the GraphQL error's
// message, and each of its extensions as a value. It still reports the
// message on the line before. A long string value keeps its end, so the line
// fits what the entrypoint reads.
func TestDispatchCommandReportsTheErrorValues(t *testing.T) {
	for _, packageName := range []string{"main", "hello"} {
		t.Run(packageName, func(t *testing.T) {
			binary := buildModuleDispatchCommand(t, &v2Module{targetVersion: errorValuesFloor}, packageName, `
import("context";"errors";"fmt";"strings";"github.com/vektah/gqlparser/v2/gqlerror")
func DaggerDispatch(_ context.Context, _ []byte, _, fnName string, _ map[string][]byte) (any, error) {
 failed := &gqlerror.Error{Message: "exit code: 1", Extensions: map[string]any{"stderr": "boom", "_type": "EXEC_ERROR", "exitCode": 1}}
 switch fnName {
 case "plain": return nil, errors.New("plain failure")
 case "listed": return nil, fmt.Errorf("run the tests: %w", gqlerror.List{failed})
 case "several": return nil, gqlerror.List{failed, failed}
 case "huge": return nil, &gqlerror.Error{Message: "exit code: 2", Extensions: map[string]any{"stderr": strings.Repeat("x\u00e9\x01", 100000) + "the end"}}
 case "long-cmd": return nil, &gqlerror.Error{Message: "exit code: 42", Extensions: map[string]any{"_type": "EXEC_ERROR", "exitCode": 42, "traceparent": "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01", "cmd": []any{"sh", "-c", strings.Repeat("a", 60000), strings.Repeat("b", 60000)}, "stdout": strings.Repeat("o", 70000), "stderr": strings.Repeat("e", 70000)}}
 }
 return nil, fmt.Errorf("run the tests: %w", failed)
}
`, nil)
			// The entrypoint gets only the last 100 KiB of a failed exec's
			// stderr, and the function may have written to it.
			reported := func(fnName string) []string {
				var stderr strings.Builder
				call := exec.CommandContext(t.Context(), binary, "engine-call", filepath.Join(t.TempDir(), "result.json"))
				call.Stdin = strings.NewReader(`{"receiverType":"Hello","fnName":"` + fnName + `","fnArgs":{}}`)
				call.Stderr = &stderr
				var exitErr *exec.ExitError
				require.ErrorAs(t, call.Run(), &exitErr)
				require.Equal(t, 2, exitErr.ExitCode())
				tail := stderr.String()
				if len(tail) > 100<<10 {
					tail = tail[len(tail)-100<<10:]
				}
				return strings.Split(strings.TrimRight(tail, "\n"), "\n")
			}
			const execValues = `{"message":"exit code: 1","values":[{"name":"_type","value":"\"EXEC_ERROR\""},{"name":"exitCode","value":"1"},{"name":"stderr","value":"\"boom\""}]}`

			lines := reported("exec")
			require.Equal(t, functionErrorMarker+`"run the tests: input: exit code: 1"`, lines[len(lines)-2])
			require.Equal(t, functionErrorValuesMarker+execValues, lines[len(lines)-1])

			// dagger.io/dagger wraps a response's errors as a list.
			lines = reported("listed")
			require.Equal(t, functionErrorValuesMarker+execValues, lines[len(lines)-1])

			lines = reported("several")
			require.True(t, strings.HasPrefix(lines[len(lines)-1], functionErrorValuesMarker) && strings.HasSuffix(lines[len(lines)-1], `"values":[]}`), lines[len(lines)-1])

			lines = reported("plain")
			require.Equal(t, functionErrorValuesMarker+`{"message":"plain failure","values":[]}`, lines[len(lines)-1])

			lines = reported("huge")
			last := lines[len(lines)-1]
			require.LessOrEqual(t, len(last), len(functionErrorValuesMarker)+64<<10)
			var huge struct {
				Message string
				Values  []struct{ Name, Value string }
			}
			require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(last, functionErrorValuesMarker)), &huge))
			require.Equal(t, "exit code: 2", huge.Message)
			require.Len(t, huge.Values, 1)
			var stderrValue string
			require.NoError(t, json.Unmarshal([]byte(huge.Values[0].Value), &stderrValue))
			require.True(t, strings.HasPrefix(stderrValue, "...") && strings.HasSuffix(stderrValue, "the end"), stderrValue[:20])
			require.True(t, utf8.ValidString(stderrValue))

			// Long strings inside the command shrink too, and short values stay whole.
			lines = reported("long-cmd")
			last = lines[len(lines)-1]
			require.True(t, strings.HasPrefix(last, functionErrorValuesMarker), last[:min(len(last), 80)])
			require.LessOrEqual(t, len(last), len(functionErrorValuesMarker)+64<<10)
			var long struct {
				Message string
				Values  []struct{ Name, Value string }
			}
			require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(last, functionErrorValuesMarker)), &long))
			require.Equal(t, "exit code: 42", long.Message)
			got := map[string]string{}
			for _, v := range long.Values {
				got[v.Name] = v.Value
			}
			require.Equal(t, `"EXEC_ERROR"`, got["_type"])
			require.Equal(t, "42", got["exitCode"])
			require.Equal(t, `"00-0123456789abcdef0123456789abcdef-0123456789abcdef-01"`, got["traceparent"])
			var cmd []string
			require.NoError(t, json.Unmarshal([]byte(got["cmd"]), &cmd))
			require.Equal(t, []string{"sh", "-c"}, cmd[:2])
			require.True(t, strings.HasPrefix(cmd[2], "...") && strings.HasSuffix(cmd[3], "b"), cmd[3][:10])
		})
	}
}

// Below errorValuesFloor, the dispatcher reports the message alone, and the
// entrypoint raises it; from the floor on, the entrypoint raises a Dagger
// Error rebuilt from the message and values on the dispatcher's last line.
func TestEntrypointRaisesTheErrorFromErrorValuesFloor(t *testing.T) {
	below, err := (&v2Module{targetVersion: identifierCasingFloor}).renderEntrypointSource("hello", ".", "golang:1.26-alpine")
	require.NoError(t, err)
	require.NotContains(t, string(below), functionErrorValuesMarker)
	dispatch, err := (&v2Module{targetVersion: identifierCasingFloor}).renderDispatchSource("hello", "example.com/hello", "hello")
	require.NoError(t, err)
	require.NotContains(t, string(dispatch), functionErrorValuesMarker)

	from, err := (&v2Module{targetVersion: errorValuesFloor}).renderEntrypointSource("hello", ".", "golang:1.26-alpine")
	require.NoError(t, err)
	require.Contains(t, string(from), `let valuesMarker = "`+functionErrorValuesMarker+`"`)
	require.Contains(t, string(from), `let last = stderr.trimSpace.split("\n").takeLast(1).join("")`)
	require.Contains(t, string(from), `raise (reported.values ?? []).reduce(Dagger.error(reported.message ?? "")) { e, v => e.withValue(v.name ?? "", (v.value ?? "null") :: Dagger.JSON!) }`)
	require.NotContains(t, string(from), "node(id:")
	require.Contains(t, string(from), `let marker = "`+functionErrorMarker+`"`)
}
