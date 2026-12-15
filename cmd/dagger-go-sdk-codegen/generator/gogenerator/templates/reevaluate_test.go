package templates

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagger/go-sdk/cmd/dagger-go-sdk-codegen/generator"
	"github.com/dagger/go-sdk/cmd/dagger-go-sdk-codegen/introspection"
)

// reevaluateSchemaJSON has a field reevaluated on every call (fresh), one
// reevaluated when its noCache argument is true (file), and an interface whose
// method returns an object.
const reevaluateSchemaJSON = `
[
  {"kind": "SCALAR", "name": "ID"},
  {"kind": "SCALAR", "name": "String"},
  {"kind": "SCALAR", "name": "Boolean"},
  {
    "kind": "OBJECT", "name": "Query",
    "fields": [
      {"name": "socketListener", "args": [], "type": {"kind": "NON_NULL", "ofType": {"kind": "OBJECT", "name": "SocketListener"}}, "directives": [{"name": "reevaluate", "args": []}]}
    ]
  },
  {
    "kind": "OBJECT", "name": "SocketListener",
    "fields": [
      {"name": "id", "args": [], "type": {"kind": "NON_NULL", "ofType": {"kind": "SCALAR", "name": "ID"}}}
    ]
  },
  {
    "kind": "OBJECT", "name": "File", "description": "",
    "fields": [
      {"name": "id", "description": "", "args": [], "type": {"kind": "NON_NULL", "ofType": {"kind": "SCALAR", "name": "ID"}}}
    ]
  },
  {
    "kind": "OBJECT", "name": "Host", "description": "",
    "fields": [
      {"name": "id", "description": "", "args": [], "type": {"kind": "NON_NULL", "ofType": {"kind": "SCALAR", "name": "ID"}}},
      {
        "name": "file", "description": "",
        "args": [
          {"name": "path", "description": "", "type": {"kind": "NON_NULL", "ofType": {"kind": "SCALAR", "name": "String"}}},
          {"name": "noCache", "description": "", "defaultValue": "false", "type": {"kind": "SCALAR", "name": "Boolean"}}
        ],
        "type": {"kind": "NON_NULL", "ofType": {"kind": "OBJECT", "name": "File"}},
        "directives": [{"name": "reevaluate", "args": [{"name": "when", "value": "[\"noCache\"]"}]}]
      },
      {
        "name": "fresh", "description": "", "args": [],
        "type": {"kind": "NON_NULL", "ofType": {"kind": "OBJECT", "name": "File"}},
        "directives": [{"name": "reevaluate", "args": []}]
      },
      {
        "name": "cached", "description": "", "args": [],
        "type": {"kind": "NON_NULL", "ofType": {"kind": "OBJECT", "name": "File"}}
      }
    ]
  },
  {
    "kind": "INTERFACE", "name": "Source", "description": "",
    "fields": [
      {"name": "id", "description": "", "args": [], "type": {"kind": "NON_NULL", "ofType": {"kind": "SCALAR", "name": "ID"}}},
      {"name": "file", "description": "", "args": [], "type": {"kind": "NON_NULL", "ofType": {"kind": "OBJECT", "name": "File"}}}
    ]
  }
]
`

func loadReevaluateSchema(t *testing.T, declared bool) *introspection.Schema {
	t.Helper()
	var types introspection.Types
	require.NoError(t, json.Unmarshal([]byte(reevaluateSchemaJSON), &types))
	schema := &introspection.Schema{Types: types}
	if declared {
		schema.Directives = []*introspection.DirectiveDef{{Name: "reevaluate"}}
	}
	generator.SetSchemaParents(schema)
	generator.SetSchema(schema)
	t.Cleanup(func() { generator.SetSchema(nil) })
	return schema
}

func TestReevaluatedFieldsRefetchIDs(t *testing.T) {
	schema := loadReevaluateSchema(t, true)
	host := renderTemplate(t, parseTemplateFiles(t, schema, "_types/object.go.tmpl"), schema.Types.Get("Host"))

	// file: reevaluated only when noCache is true.
	require.Contains(t, host, "refetchID := r.refetchID")
	require.Contains(t, host, "refetchID = true")
	require.Contains(t, host, "refetchID: refetchID,")
	// fresh: always reevaluated; cached: inherits its receiver's flag.
	require.Contains(t, host, "refetchID: true,")
	require.Contains(t, host, "refetchID: r.refetchID,")
	// ID: remembered unless the object must be reevaluated.
	require.Contains(t, host, "if r.refetchID {")
	require.Contains(t, host, "memoizedID(ctx, r.query,")

	// An interface method may dispatch to an implementation that must be
	// reevaluated, so objects it returns always refetch their ID.
	tree, err := buildTemplateTree(GoTemplateFuncs(schema, nil, "v0.0.0", generator.Config{Names: styled}))
	require.NoError(t, err)
	ifaceTmpl := tree.Lookup("_types/interface.go.tmpl")
	require.NotNil(t, ifaceTmpl)
	source := renderTemplate(t, ifaceTmpl, schema.Types.Get("Source"))
	require.Contains(t, source, "refetchID: true,")
	require.NotContains(t, source, "refetchID: r.refetchID,")
}

func TestIDsNotRememberedWithoutReevaluateDirective(t *testing.T) {
	schema := loadReevaluateSchema(t, false)
	host := renderTemplate(t, parseTemplateFiles(t, schema, "_types/object.go.tmpl"), schema.Types.Get("Host"))
	require.NotContains(t, host, "refetchID")
	require.NotContains(t, host, "memoizedID")
}

// Generated bindings reach Loaded only as core.Loaded, so this SDK defines it
// for the core library alone; dagger/dagger 1aaeba3120 also defines it in
// module bindings.
func TestCoreLibraryObjectsKeepLoadedIDs(t *testing.T) {
	schema := loadReevaluateSchema(t, true)
	for _, coreLibrary := range []bool{true, false} {
		tree, err := buildTemplateTree(GoTemplateFuncs(schema, nil, "v0.0.0", generator.Config{Names: styled, CoreLibrary: coreLibrary}))
		require.NoError(t, err)
		file := renderTemplate(t, tree.Lookup("_types/object.go.tmpl"), schema.Types.Get("File"))
		require.Equal(t, coreLibrary, strings.Contains(file, `func (r *File) withLoadedID(q *querybuilder.Selection, id ID) *File {
	return &File{query: q, id: &id}
}`))
	}
}

func TestSocketListenerSharesOneLazyID(t *testing.T) {
	schema := loadReevaluateSchema(t, true)
	query := renderTemplate(t, parseTemplateFiles(t, schema, "_types/object.go.tmpl"), schema.Types.Get("Query"))
	require.Contains(t, query, `selectNode(r.query.Root(), &SocketListener{query: r.query.Select("socketListener")}, "SocketListener")`)
}
