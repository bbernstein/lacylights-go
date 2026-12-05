package resolvers

// =============================================================================
// Tenancy class for every GraphQL root field.
//
// testdata/tenancy_root_fields.txt gives every Query, Mutation and
// Subscription root field one tenancy class: the access rule the field should
// follow. A new root field fails TestTenancy_EveryRootFieldIsClassified until
// it has a line.
//
// Line format: "<Object>.<field> <class>". One line per root field, no blank
// lines, no comments, lines sorted byte-wise, and the file ends with one
// newline.
//
// Classes:
//   - pre-auth: runs with no identity. The pre-auth lines must equal
//     preAuthRootFields in auth_gate.go.
//   - self: acts only on the caller's own user, sessions, invitations or
//     credentials.
//   - admin: system admin only. This includes host-wide settings, Wi-Fi and
//     access point control, Art-Net, the fade update rate, software updates
//     and fixture library edits and deletes. Mutation.startAPMode is admin but
//     is also open, with no identity, to callers on this host
//     (directLoopbackRootFields).
//   - group: acts on a user group named by an argument, returns only rows
//     from the caller's groups, or creates a project in one of the caller's
//     groups.
//   - project(<ref>,...): reads or changes rows that belong to one project.
//     The caller must be a member of that project's group.
//   - shared-rig: state of the one shared server and lighting rig: DMX
//     output, blackout, grand master, fade to black, channel values, playback
//     status, and server, network and Wi-Fi status and settings reads. Open
//     to every signed-in identity. Query.wifiStatus is shared-rig and is
//     also open, with no identity, to callers on this host
//     (directLoopbackRootFields). TestTenancy_DirectLoopbackFields fails
//     when that list changes, so this note is kept up to date.
//     Query.globalPlaybackStatus, Subscription.globalPlaybackStatusUpdated
//     and Query.modulatorStatus are shared-rig on purpose (decision 33A):
//     the rig plays one show at a time, so its status shows every signed-in
//     identity the running cue list's and effects' IDs and names.
//     Query.currentActiveLook is todo, not shared-rig, because it returns
//     the whole Look row, not just status.
//   - global-library: shared data that is not the live rig: the fixture
//     definition library and its imports, OFL import status and the export
//     table catalog.
//   - todo: the rule is decided by a later change. Only the fields in
//     tenancyTodoFields may use it.
//
// A project(...) class lists refs, each "<entity>:<path>":
//   - no spaces; refs separated by ","; refs sorted byte-wise and unique;
//   - each path appears in only one ref, so it names exactly one entity;
//   - <path> is an argument name followed by "."-separated input object
//     field names (lists are walked through, with no [] notation), and it
//     must end at a field whose type is ID;
//   - every ID path of the field's arguments, at any depth, must be listed;
//   - an argument named like a row ID (id, ids, a tenancyArgEntities name,
//     or a name ending in Id, Ids, ID or IDs, but not SSID or SSIDs) must be
//     typed ID, and a field outside project(...) must not take a project's
//     row (see TestTenancy_OnlyProjectFieldsTakeProjectRows);
//   - at least one ref must name a project's row: a line whose refs are all
//     library or userGroup gives the later check no project to look at;
//   - a ref whose path ends in bare id or ids names the entity in the field
//     name (deleteCue takes a cue; see tenancyBareIDEntity). When the bare
//     id sits inside an input object (input.id), the input type's name must
//     name the same entity (UpdateFixtureGroupInput), or the ref needs a
//     tenancyNestedBareIDOverrides entry;
//   - <entity> is one of tenancyEntities. "scope" is the look, cue list or
//     look board chosen by another argument; "library" is a fixture
//     definition or mode ID; "userGroup" is a user group ID and is used only
//     by Mutation.updateProject's input.groupId.
//
// Some update fields reuse a create input type, so the golden file lists an
// ID the resolver never reads today: Mutation.updateProject ignores
// input.groupId (it does not move the project to another group),
// Mutation.updateCueList ignores input.projectId, and Mutation.updateCue
// ignores input.cueListId. They are listed because every ID path must be.
// The later change that adds these checks must either ignore them or refuse
// a value that differs from the row's current group, project or cue list.
// Moving a row between groups or projects through them is not a decided
// rule.
//
// Mutation.importProject and Mutation.importProjectFromEos are written as
// project(project:options.targetProjectId), which covers an import into an
// existing project. With no target project, or in CREATE mode (which ignores
// the target), they create a new project in one of the caller's groups, the
// same rule as Mutation.createProject. Which group that is when the caller
// has more than one is the open question already listed for
// Mutation.importProjectFromQLC; the same decision covers these two.
//
// Query.exportDataTable is written as project(project:projectId,...). For the
// FIXTURE_LIBRARY table projectId may be null; the export then reads only the
// global fixture library and follows the global-library rule. A projectId
// given with FIXTURE_LIBRARY is still checked with the project rule.
//
// A previewSession ref is checked through the session's project, like every
// other row. Whether only the user who started a preview may change it is
// left to the later change that adds the preview checks.
// =============================================================================

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
)

const tenancyGoldenFile = "testdata/tenancy_root_fields.txt"

// Tenancy class names.
const (
	tenancyPreAuth       = "pre-auth"
	tenancySelf          = "self"
	tenancyAdmin         = "admin"
	tenancyGroup         = "group"
	tenancyProject       = "project"
	tenancySharedRig     = "shared-rig"
	tenancyGlobalLibrary = "global-library"
	tenancyTodo          = "todo"
)

var tenancyClassNames = []string{
	tenancyPreAuth, tenancySelf, tenancyAdmin, tenancyGroup, tenancyProject,
	tenancySharedRig, tenancyGlobalLibrary, tenancyTodo,
}

// tenancyEntities are the row kinds a project(...) ref can name.
var tenancyEntities = map[string]bool{
	"project":         true,
	"fixture":         true,
	"instanceChannel": true,
	"look":            true,
	"cueList":         true,
	"cue":             true,
	"lookBoard":       true,
	"lookBoardButton": true,
	"fixtureGroup":    true,
	"effect":          true,
	"effectFixture":   true,
	"effectChannel":   true,
	"previewSession":  true,
	"operation":       true,
	"scope":           true,
	"library":         true,
	"userGroup":       true,
}

// tenancyTodoFields are the only fields that may use the todo class. Each one
// is decided by a later change. The list is sorted byte-wise.
//
// The four "not built" fields are sign-in and recovery flows. Today each one
// only returns "not enabled". They act on the user named by an email or a
// token, not on the caller, so "self" does not fit them; their rule is set
// when they are built.
var tenancyTodoFields = []string{
	"Mutation.appleSignIn",          // not built
	"Mutation.importProjectFromQLC", // which group gets the new project
	"Mutation.requestPasswordReset", // not built
	"Mutation.resetPassword",        // not built
	"Mutation.verifyEmail",          // not built
	"Query.currentActiveLook",       // shared rig or project
}

// tenancyArgEntities gives the entity a ref must use when its path ends in one
// of these names. Bare id and ids are checked by field name instead (see
// tenancyBareIDEntity), and groupId is listed in tenancyProjectGroupIDs. A
// ref whose path ends in any other name fails
// TestTenancy_RefEntityMatchesArgName until the name is added here.
// Outside project(...) lines, TestTenancy_OnlyProjectFieldsTakeProjectRows
// uses this map to find arguments that name a project's row, and fails on an
// ID path whose name is in neither this map nor tenancyNonProjectIDNames.
var tenancyArgEntities = map[string]string{
	"projectId":       "project",
	"projectIds":      "project",
	"targetProjectId": "project",
	"lookId":          "look",
	"lookIds":         "look",
	"lookId1":         "look",
	"lookId2":         "look",
	"sourceLookId":    "look",
	"targetLookIds":   "look",
	"fixtureId":       "fixture",
	"fixtureIds":      "fixture",
	"usesFixture":     "fixture",
	"cueListId":       "cueList",
	"cueListIds":      "cueList",
	"cueId":           "cue",
	"cueIds":          "cue",
	"lookBoardId":     "lookBoard",
	"lookBoardIds":    "lookBoard",
	"buttonId":        "lookBoardButton",
	"buttonIds":       "lookBoardButton",
	"effectId":        "effect",
	"effectFixtureId": "effectFixture",
	"sessionId":       "previewSession",
	"operationId":     "operation",
	"channelId":       "instanceChannel",
	"definitionId":    "library",
	"definitionIds":   "library",
	"modeId":          "library",
	"scopeId":         "scope",
}

// tenancyNonProjectIDNames are argument names that always name a row that is
// not a project's row. Outside project(...) lines, an ID path ending in one of
// these names needs no tenancyNotProjectRows entry. groupId is not here: it
// can name a user group or a fixture group, so each groupId outside
// project(...) lines is listed in tenancyNotProjectRows.
var tenancyNonProjectIDNames = map[string]string{
	"userId":        "a user",
	"defaultUserId": "a user",
	"deviceId":      "a device",
	"invitationId":  "a group invitation",
}

// tenancyProjectGroupIDs gives the entity of every groupId ref in a
// project(...) line, keyed "<field> <path>". The name groupId can mean a
// fixture group or a user group, and the argument's place does not tell them
// apart (addFixturesToGroup's top-level groupId is a fixture group), so each
// one is written down here. A new groupId in a project(...) line fails
// TestTenancy_RefEntityMatchesArgName until it is added, and an entry no ref
// uses fails too. groupId outside project(...) lines is listed in
// tenancyNotProjectRows instead.
var tenancyProjectGroupIDs = map[string]string{
	"Mutation.addFixturesToGroup groupId":           "fixtureGroup",
	"Mutation.removeFixturesFromGroup groupId":      "fixtureGroup",
	"Mutation.reorderFixturesInGroup input.groupId": "fixtureGroup",
	"Mutation.updateProject input.groupId":          "userGroup", // CreateProjectInput's groupId; UpdateProject ignores it today (see the header)
}

// tenancyRef is one "<entity>:<path>" ref of a project(...) class.
type tenancyRef struct{ entity, path string }

func (r tenancyRef) String() string { return r.entity + ":" + r.path }

// tenancyClass is the parsed class of one golden line.
type tenancyClass struct {
	name string       // one of tenancyClassNames
	refs []tenancyRef // only for name == "project"
}

// parseTenancyLine parses one golden line into its field key and class.
func parseTenancyLine(line string) (key string, class tenancyClass, err error) {
	key, rest, ok := strings.Cut(line, " ")
	if !ok || key == "" || rest == "" {
		return "", tenancyClass{}, fmt.Errorf("line %q: want \"<Object>.<field> <class>\"", line)
	}
	if strings.ContainsAny(rest, " \t") {
		return "", tenancyClass{}, fmt.Errorf("line %q: the class must not contain spaces", line)
	}
	name, args, hasParens := strings.Cut(rest, "(")
	if !slices.Contains(tenancyClassNames, name) {
		return "", tenancyClass{}, fmt.Errorf("line %q: unknown class %q", line, name)
	}
	if name != tenancyProject {
		if hasParens {
			return "", tenancyClass{}, fmt.Errorf("line %q: only the project class takes refs", line)
		}
		return key, tenancyClass{name: name}, nil
	}
	if !hasParens {
		return "", tenancyClass{}, fmt.Errorf("line %q: project needs refs, as project(<entity>:<path>,...)", line)
	}
	inner, ok := strings.CutSuffix(args, ")")
	if !ok || inner == "" || strings.ContainsAny(inner, "()") {
		return "", tenancyClass{}, fmt.Errorf("line %q: project needs refs, as project(<entity>:<path>,...)", line)
	}
	var refs []tenancyRef
	var prev string
	paths := make(map[string]bool)
	for _, raw := range strings.Split(inner, ",") {
		entity, path, ok := strings.Cut(raw, ":")
		if !ok || entity == "" || path == "" {
			return "", tenancyClass{}, fmt.Errorf("line %q: ref %q must be <entity>:<path>", line, raw)
		}
		if !tenancyEntities[entity] {
			return "", tenancyClass{}, fmt.Errorf("line %q: unknown entity %q", line, entity)
		}
		if slices.Contains(strings.Split(path, "."), "") {
			return "", tenancyClass{}, fmt.Errorf("line %q: ref %q has an empty path segment", line, raw)
		}
		switch {
		case raw == prev:
			return "", tenancyClass{}, fmt.Errorf("line %q: duplicate ref %q", line, raw)
		case raw < prev:
			return "", tenancyClass{}, fmt.Errorf("line %q: refs must be sorted (%q before %q)", line, raw, prev)
		}
		if paths[path] {
			return "", tenancyClass{}, fmt.Errorf("line %q: path %q is listed with more than one entity", line, path)
		}
		paths[path] = true
		prev = raw
		refs = append(refs, tenancyRef{entity: entity, path: path})
	}
	if !slices.ContainsFunc(refs, func(ref tenancyRef) bool {
		return ref.entity != "library" && ref.entity != "userGroup"
	}) {
		return "", tenancyClass{}, fmt.Errorf("line %q: project needs at least one ref to a project's row, not only library or userGroup", line)
	}
	return key, tenancyClass{name: name, refs: refs}, nil
}

// readTenancyGolden parses the golden file into field key -> class.
func readTenancyGolden(t *testing.T) map[string]tenancyClass {
	t.Helper()
	raw, err := os.ReadFile(tenancyGoldenFile)
	require.NoError(t, err)
	text := string(raw)
	require.True(t, strings.HasSuffix(text, "\n") && !strings.HasSuffix(text, "\n\n"),
		"%s must end with exactly one newline", tenancyGoldenFile)
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	assert.True(t, slices.IsSorted(lines), "%s must stay sorted", tenancyGoldenFile)

	classes := make(map[string]tenancyClass, len(lines))
	for i, line := range lines {
		require.NotEmpty(t, line, "blank line %d in %s", i+1, tenancyGoldenFile)
		key, class, err := parseTenancyLine(line)
		require.NoError(t, err, "%s line %d", tenancyGoldenFile, i+1)
		_, dup := classes[key]
		require.False(t, dup, "duplicate line for %s in %s", key, tenancyGoldenFile)
		classes[key] = class
	}
	return classes
}

// rootFieldsByKey maps "Object.field" to its definition.
func rootFieldsByKey(schema *ast.Schema) map[string]*ast.FieldDefinition {
	out := make(map[string]*ast.FieldDefinition)
	for _, f := range allRootFields(schema) {
		out[f.key()] = f.def
	}
	return out
}

// tenancyKeysOfClass returns the sorted keys whose class is name.
func tenancyKeysOfClass(classes map[string]tenancyClass, name string) []string {
	var out []string
	for key, class := range classes {
		if class.name == name {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out
}

// resolveTenancyPath walks path from the field's arguments through input
// objects. It returns the type the path ends at and the input object that
// holds the last segment ("" when the path is a single argument).
func resolveTenancyPath(schema *ast.Schema, def *ast.FieldDefinition, path string) (*ast.Type, string, error) {
	segments := strings.Split(path, ".")
	arg := def.Arguments.ForName(segments[0])
	if arg == nil {
		return nil, "", fmt.Errorf("%q is not an argument", segments[0])
	}
	typ, parent := arg.Type, ""
	for _, seg := range segments[1:] {
		obj := schema.Types[typ.Name()]
		if obj == nil || obj.Kind != ast.InputObject {
			return nil, "", fmt.Errorf("segment %q: %s is not an input object", seg, typ.Name())
		}
		field := obj.Fields.ForName(seg)
		if field == nil {
			return nil, "", fmt.Errorf("segment %q is not a field of %s", seg, obj.Name)
		}
		typ, parent = field.Type, obj.Name
	}
	return typ, parent, nil
}

// tenancyLeaf is where an argument path ends: the input object that holds the
// last segment ("" for an argument) and the named type of that segment.
type tenancyLeaf struct{ parent, typ string }

// tenancyArgLeaves returns every path from the field's arguments, through
// input objects and lists, that ends at a field that is not an input object
// (a scalar or an enum). It stops where an input object holds itself (see
// tenancyRecursiveArgPaths).
func tenancyArgLeaves(schema *ast.Schema, def *ast.FieldDefinition) map[string]tenancyLeaf {
	leaves, _ := tenancyArgWalk(schema, def)
	return leaves
}

// tenancyRecursiveArgPaths returns the sorted argument paths where an input
// object holds itself again (filter.inner for input Filter { inner: Filter }).
// tenancyArgLeaves stops there, so no ID below such a path is ever seen.
func tenancyRecursiveArgPaths(schema *ast.Schema, def *ast.FieldDefinition) []string {
	_, recursive := tenancyArgWalk(schema, def)
	slices.Sort(recursive)
	return recursive
}

// tenancyArgWalk walks the field's arguments for tenancyArgLeaves and
// tenancyRecursiveArgPaths.
func tenancyArgWalk(schema *ast.Schema, def *ast.FieldDefinition) (map[string]tenancyLeaf, []string) {
	out := make(map[string]tenancyLeaf)
	var recursive []string
	var walk func(prefix, parent string, typ *ast.Type, onPath map[string]bool)
	walk = func(prefix, parent string, typ *ast.Type, onPath map[string]bool) {
		name := typ.Name() // Name unwraps lists.
		obj := schema.Types[name]
		if obj == nil || obj.Kind != ast.InputObject {
			out[prefix] = tenancyLeaf{parent: parent, typ: name}
			return
		}
		if onPath[name] {
			recursive = append(recursive, prefix)
			return
		}
		onPath[name] = true
		for _, field := range obj.Fields {
			walk(prefix+"."+field.Name, name, field.Type, onPath)
		}
		delete(onPath, name)
	}
	for _, arg := range def.Arguments {
		walk(arg.Name, "", arg.Type, map[string]bool{})
	}
	return out, recursive
}

// tenancyIDPaths returns every path from the field's arguments, through input
// objects and lists, that ends at a field of type ID. Values are the input
// object that holds the last segment ("" for an argument).
func tenancyIDPaths(schema *ast.Schema, def *ast.FieldDefinition) map[string]string {
	out := make(map[string]string)
	for path, leaf := range tenancyArgLeaves(schema, def) {
		if leaf.typ == "ID" {
			out[path] = leaf.parent
		}
	}
	return out
}

// tenancyLastSegment returns the last "."-separated segment of a path.
func tenancyLastSegment(path string) string {
	return path[strings.LastIndex(path, ".")+1:]
}

// looksLikeIDName reports whether an argument or input field name names a
// row ID: id, ids, a name in tenancyArgEntities, or a name ending in Id, Ids,
// ID or IDs. A name ending in SSID or SSIDs is a Wi-Fi network name, not a
// row ID.
func looksLikeIDName(name string) bool {
	if name == "id" || name == "ids" {
		return true
	}
	if _, ok := tenancyArgEntities[name]; ok {
		return true
	}
	base := strings.TrimSuffix(name, "s")
	if strings.HasSuffix(base, "SSID") {
		return false
	}
	return strings.HasSuffix(base, "Id") || strings.HasSuffix(base, "ID")
}

// tenancyMistypedIDPaths returns the sorted argument paths of def whose last
// segment names a row ID (looksLikeIDName) but whose type is not ID. Such a
// path would be missed by tenancyIDPaths, so no project(...) ref would be
// required for it.
func tenancyMistypedIDPaths(schema *ast.Schema, def *ast.FieldDefinition) []string {
	var out []string
	for path, leaf := range tenancyArgLeaves(schema, def) {
		if leaf.typ != "ID" && looksLikeIDName(tenancyLastSegment(path)) {
			out = append(out, path)
		}
	}
	slices.Sort(out)
	return out
}

// tenancyNotProjectRows lists argument paths, outside project(...) lines, that
// could name a project's row but do not: a name in tenancyArgEntities, a bare
// id or ids, a groupId, or a name the tests do not know yet. Each entry says
// what the ID names. When a new field trips
// TestTenancy_OnlyProjectFieldsTakeProjectRows and its ID is not a project's
// row, add an entry here rather than renaming the argument.
var tenancyNotProjectRows = map[string]bool{
	"Mutation.addDeviceToGroup groupId":                  true, // a user group
	"Mutation.addUserToGroup groupId":                    true, // a user group
	"Mutation.approveDevice groupId":                     true, // a user group
	"Mutation.bulkCreateProjects input.projects.groupId": true, // the user group of the new project
	"Mutation.createProject input.groupId":               true, // the user group of the new project
	"Mutation.deleteFixtureDefinition id":                true, // a fixture library definition
	"Mutation.deleteUser id":                             true, // a user
	"Mutation.deleteUserGroup id":                        true, // a user group
	"Mutation.inviteToGroup groupId":                     true, // a user group
	"Mutation.removeDeviceFromGroup groupId":             true, // a user group
	"Mutation.removeUserFromGroup groupId":               true, // a user group
	"Mutation.revokeDevice id":                           true, // a device
	"Mutation.revokeSession sessionId":                   true, // a sign-in session, not a preview session
	"Mutation.updateDevice id":                           true, // a device
	"Mutation.updateFixtureDefinition id":                true, // a fixture library definition
	"Mutation.updateGroupMemberRole groupId":             true, // a user group
	"Mutation.updateUser id":                             true, // a user
	"Mutation.updateUserGroup id":                        true, // a user group
	"Query.device id":                                    true, // a device
	"Query.fixtureDefinition id":                         true, // a fixture library definition
	"Query.fixtureDefinitionsByIds ids":                  true, // fixture library definitions
	"Query.groupInvitations groupId":                     true, // a user group
	"Query.user id":                                      true, // a user
	"Query.userGroup id":                                 true, // a user group
}

// tenancyBareIDPaths returns the sorted ID paths of def whose last segment is
// a bare id or ids. The name does not say which row it is, so outside
// project(...) lines each one must be listed in tenancyNotProjectRows.
func tenancyBareIDPaths(schema *ast.Schema, def *ast.FieldDefinition) []string {
	var out []string
	for path := range tenancyIDPaths(schema, def) {
		if last := tenancyLastSegment(path); last == "id" || last == "ids" {
			out = append(out, path)
		}
	}
	slices.Sort(out)
	return out
}

// tenancyOtherIDPaths returns the sorted ID paths of def whose last segment
// is not id or ids and is in neither tenancyArgEntities nor
// tenancyNonProjectIDNames: a groupId, or a name the tests do not know yet.
// Outside project(...) lines each one must be listed in tenancyNotProjectRows,
// so a new name like effectChannelId or a fixture group's groupId cannot pass
// with no project check.
func tenancyOtherIDPaths(schema *ast.Schema, def *ast.FieldDefinition) []string {
	var out []string
	for path := range tenancyIDPaths(schema, def) {
		last := tenancyLastSegment(path)
		_, known := tenancyArgEntities[last]
		_, notProject := tenancyNonProjectIDNames[last]
		if last != "id" && last != "ids" && !known && !notProject {
			out = append(out, path)
		}
	}
	slices.Sort(out)
	return out
}

// tenancyProjectScopedPaths returns the sorted ID paths of def whose last
// segment names a row that belongs to a project (tenancyArgEntities, except
// library). groupId is left out here; tenancyOtherIDPaths covers it.
func tenancyProjectScopedPaths(schema *ast.Schema, def *ast.FieldDefinition) []string {
	var out []string
	for path := range tenancyIDPaths(schema, def) {
		entity, ok := tenancyArgEntities[tenancyLastSegment(path)]
		if ok && entity != "library" {
			out = append(out, path)
		}
	}
	slices.Sort(out)
	return out
}

func TestTenancy_ParseLine(t *testing.T) {
	valid := []struct {
		line  string
		key   string
		class tenancyClass
	}{
		{"Query.me pre-auth", "Query.me", tenancyClass{name: tenancyPreAuth}},
		{"Query.users admin", "Query.users", tenancyClass{name: tenancyAdmin}},
		{"Query.dmxOutput shared-rig", "Query.dmxOutput", tenancyClass{name: tenancySharedRig}},
		{"Query.look project(look:id)", "Query.look", tenancyClass{
			name: tenancyProject, refs: []tenancyRef{{"look", "id"}},
		}},
		{"Query.compareLooks project(look:lookId1,look:lookId2)", "Query.compareLooks", tenancyClass{
			name: tenancyProject, refs: []tenancyRef{{"look", "lookId1"}, {"look", "lookId2"}},
		}},
		{"Mutation.updateProject project(project:id,userGroup:input.groupId)", "Mutation.updateProject", tenancyClass{
			name: tenancyProject, refs: []tenancyRef{{"project", "id"}, {"userGroup", "input.groupId"}},
		}},
	}
	for _, tc := range valid {
		t.Run(tc.line, func(t *testing.T) {
			key, class, err := parseTenancyLine(tc.line)
			require.NoError(t, err)
			assert.Equal(t, tc.key, key)
			assert.Equal(t, tc.class, class)
		})
	}

	invalid := []struct{ name, line string }{
		{"no space", "Query.me"},
		{"empty class", "Query.me "},
		{"unknown class", "Query.x tenant"},
		{"empty refs", "Query.x project()"},
		{"project without parens", "Query.x project"},
		{"parens on non-project class", "Query.x admin(project:id)"},
		{"unknown entity", "Query.x project(user:id)"},
		{"ref with no colon", "Query.x project(lookid)"},
		{"ref with empty path", "Query.x project(look:)"},
		{"ref with empty segment", "Query.x project(look:input..id)"},
		{"unsorted refs", "Query.x project(look:b,look:a)"},
		{"duplicate ref", "Query.x project(look:a,look:a)"},
		{"one path, two entities", "Query.x project(cue:id,look:id)"},
		{"space inside parens", "Query.x project(look:a, look:b)"},
		{"missing close paren", "Query.x project(look:a"},
		{"text after close paren", "Query.x project(look:a)x"},
		{"only a library ref", "Query.x project(library:definitionId)"},
		{"only library and userGroup refs", "Query.x project(library:modeId,userGroup:groupId)"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := parseTenancyLine(tc.line)
			assert.Error(t, err, "line %q", tc.line)
		})
	}
}

func TestTenancy_EveryRootFieldIsClassified(t *testing.T) {
	classes := readTenancyGolden(t)
	fields := rootFieldsByKey(authGateSchema())

	for _, key := range slices.Sorted(maps.Keys(fields)) {
		_, ok := classes[key]
		assert.True(t, ok,
			"classify %s in %s; see the class list at the top of tenancy_golden_test.go", key, tenancyGoldenFile)
	}
	for _, key := range slices.Sorted(maps.Keys(classes)) {
		_, ok := fields[key]
		assert.True(t, ok,
			"%s is in %s but not in the schema; remove or rename its line", key, tenancyGoldenFile)
	}
}

func TestTenancy_PreAuthMatchesAuthGate(t *testing.T) {
	preAuth := tenancyKeysOfClass(readTenancyGolden(t), tenancyPreAuth)
	assert.Equal(t, slices.Sorted(maps.Keys(preAuthRootFields)), preAuth,
		"the pre-auth lines in %s must equal preAuthRootFields in auth_gate.go", tenancyGoldenFile)
	// A tripwire on purpose: opening a field before sign-in must also change
	// this count, so the change is easy to see in review.
	assert.Len(t, preAuth, 11)
}

// TestTenancy_DirectLoopbackFields fails when directLoopbackRootFields in
// auth_gate.go changes, so the header note about fields open to callers on
// this host is kept up to date.
func TestTenancy_DirectLoopbackFields(t *testing.T) {
	classes := readTenancyGolden(t)
	got := make(map[string]string)
	for key := range directLoopbackRootFields {
		got[key] = classes[key].name
	}
	assert.Equal(t, map[string]string{
		"Mutation.startAPMode": tenancyAdmin,
		"Query.wifiStatus":     tenancySharedRig,
	}, got, "update the admin and shared-rig notes at the top of this file, then this map")
}

func TestTenancy_TodoIsLimited(t *testing.T) {
	todo := tenancyKeysOfClass(readTenancyGolden(t), tenancyTodo)
	assert.Equal(t, tenancyTodoFields, todo,
		"only %v may be todo in %s", tenancyTodoFields, tenancyGoldenFile)
}

func TestTenancy_ProjectRefsResolveInSchema(t *testing.T) {
	classes := readTenancyGolden(t)
	schema := authGateSchema()
	fields := rootFieldsByKey(schema)

	for _, key := range tenancyKeysOfClass(classes, tenancyProject) {
		def := fields[key]
		if def == nil {
			continue // TestTenancy_EveryRootFieldIsClassified reports it.
		}
		for _, ref := range classes[key].refs {
			typ, _, err := resolveTenancyPath(schema, def, ref.path)
			if !assert.NoError(t, err, "%s: ref %s", key, ref) {
				continue
			}
			assert.Equal(t, "ID", typ.Name(), "%s: ref %s ends at %s, not ID", key, ref, typ.Name())
		}
	}
}

func TestTenancy_ProjectRefsAreComplete(t *testing.T) {
	classes := readTenancyGolden(t)
	schema := authGateSchema()
	fields := rootFieldsByKey(schema)

	for _, key := range tenancyKeysOfClass(classes, tenancyProject) {
		def := fields[key]
		if def == nil {
			continue // TestTenancy_EveryRootFieldIsClassified reports it.
		}
		idPaths := tenancyIDPaths(schema, def)
		listed := make(map[string]bool)
		for _, ref := range classes[key].refs {
			listed[ref.path] = true
		}
		for _, path := range slices.Sorted(maps.Keys(idPaths)) {
			assert.True(t, listed[path], "%s: list %s as <entity>:%s", key, path, path)
		}
		for _, path := range slices.Sorted(maps.Keys(listed)) {
			_, ok := idPaths[path]
			assert.True(t, ok, "%s: %s is not an ID path", key, path)
		}
	}
}

// tenancyBareIDOverrides gives the entity of a bare id or ids ref for the few
// fields whose name does not say it (see tenancyBareIDEntity). Each entry
// must be used and must differ from what the field name gives.
var tenancyBareIDOverrides = map[string]string{
	// The id is the effect channel to remove, not the effect fixture.
	"Mutation.removeChannelFromEffectFixture": "effectChannel",
}

// tenancyNestedBareIDOverrides gives the entity of a bare id or ids that sits
// inside an input object, keyed "<field key> <path>", when the input type's
// name does not name the same entity as the field (for example a cue effect
// id inside a cue's input). Each entry must be used. It is empty today: every
// nested bare id is in an input type named after the field's entity.
var tenancyNestedBareIDOverrides = map[string]string{}

// tenancyBareIDEntityFromType returns the entity an input type's name names,
// with the same whole-word rule as tenancyBareIDEntityFromName:
// UpdateFixtureGroupInput gives fixtureGroup.
func tenancyBareIDEntityFromType(typeName string) string {
	return tenancyBareIDEntityFromName("Input." + typeName)
}

// tenancyBareIDEntity returns the entity a bare id or ids ref of the field key
// must name: the tenancyBareIDOverrides entry, or else
// tenancyBareIDEntityFromName.
func tenancyBareIDEntity(key string) string {
	if entity, ok := tenancyBareIDOverrides[key]; ok {
		return entity
	}
	return tenancyBareIDEntityFromName(key)
}

// tenancyBareIDEntityFromName returns the project-row entity the field name
// names, matching whole camelCase words; the entity's last word may also
// match its plural (cuesByIds gives cue). When several entity names appear,
// the longest wins only if every other one is part of it (updateEffectChannel
// gives effectChannel, not effect). It returns "" when no entity name appears
// as whole words (lookupThing does not name look), or when two names appear
// side by side (updateCueEffect): such a field needs a tenancyBareIDOverrides
// entry. scope, library and userGroup are never named by a bare id, so they
// are skipped.
func tenancyBareIDEntityFromName(key string) string {
	_, field, _ := strings.Cut(key, ".")
	words := tenancyCamelWords(field)
	type match struct {
		entity     string
		start, end int // word span [start, end)
	}
	var matches []match
	for _, entity := range slices.Sorted(maps.Keys(tenancyEntities)) {
		switch entity {
		case "scope", "library", "userGroup":
			continue
		}
		want := tenancyCamelWords(entity)
		for start := 0; start+len(want) <= len(words); start++ {
			ok := true
			for j, w := range want {
				got := words[start+j]
				if got != w && (j < len(want)-1 || got != w+"s") {
					ok = false
					break
				}
			}
			if ok {
				matches = append(matches, match{entity, start, start + len(want)})
			}
		}
	}
	if len(matches) == 0 {
		return ""
	}
	best := matches[0]
	for _, m := range matches[1:] {
		if m.end-m.start > best.end-best.start {
			best = m
		}
	}
	for _, m := range matches {
		if m.start < best.start || m.end > best.end {
			return "" // two entity names side by side: ambiguous.
		}
	}
	return best.entity
}

// tenancyCamelWords splits a camelCase name into lower-case words:
// deleteCueList gives [delete cue list].
func tenancyCamelWords(name string) []string {
	var words []string
	start := 0
	for i := 1; i < len(name); i++ {
		if name[i] >= 'A' && name[i] <= 'Z' {
			words = append(words, strings.ToLower(name[start:i]))
			start = i
		}
	}
	return append(words, strings.ToLower(name[start:]))
}

func TestTenancy_BareIDEntity(t *testing.T) {
	for key, want := range map[string]string{
		"Mutation.deleteCue":                      "cue",
		"Mutation.deleteCueList":                  "cueList",
		"Query.cuesByIds":                         "cue",
		"Mutation.updateEffectChannel":            "effectChannel",
		"Mutation.updateEffectFixture":            "effectFixture",
		"Mutation.bulkDeleteFixtureGroups":        "fixtureGroup",
		"Mutation.deleteFixtureInstance":          "fixture",
		"Query.lookBoardButton":                   "lookBoardButton",
		"Mutation.removeChannelFromEffectFixture": "effectChannel",
		"Query.me": "",
	} {
		assert.Equal(t, want, tenancyBareIDEntity(key), key)
	}
	assert.Equal(t, "effectFixture", tenancyBareIDEntityFromName("Mutation.removeChannelFromEffectFixture"))

	// Whole words only, plurals allowed, and no guess when two names sit
	// side by side.
	for key, want := range map[string]string{
		"Query.cueListsByIds":      "cueList",
		"Query.lookBoardsByIds":    "lookBoard",
		"Mutation.updateCueEffect": "",
		"Query.lookupThing":        "",
		"Query.cueing":             "",
	} {
		assert.Equal(t, want, tenancyBareIDEntityFromName(key), key)
	}
	assert.Equal(t, []string{"delete", "cue", "list"}, tenancyCamelWords("deleteCueList"))

	// Input type names use the same rule.
	for typeName, want := range map[string]string{
		"UpdateFixtureGroupInput": "fixtureGroup",
		"UpdateCueInput":          "cue",
		"CueEffectInput":          "",
		"BulkThingInput":          "",
	} {
		assert.Equal(t, want, tenancyBareIDEntityFromType(typeName), typeName)
	}
}

func TestTenancy_RefEntityMatchesArgName(t *testing.T) {
	classes := readTenancyGolden(t)
	schema := authGateSchema()
	fields := rootFieldsByKey(schema)

	var userGroupRefs []string
	usedOverrides := make(map[string]bool)
	usedNested := make(map[string]bool)
	usedGroupIDs := make(map[string]bool)
	for _, key := range tenancyKeysOfClass(classes, tenancyProject) {
		def := fields[key]
		if def == nil {
			continue // TestTenancy_EveryRootFieldIsClassified reports it.
		}
		for _, ref := range classes[key].refs {
			if ref.entity == "userGroup" {
				userGroupRefs = append(userGroupRefs, key+" "+ref.String())
			}
			_, parent, err := resolveTenancyPath(schema, def, ref.path)
			if err != nil {
				continue // TestTenancy_ProjectRefsResolveInSchema reports it.
			}
			last := tenancyLastSegment(ref.path)
			want, ok := tenancyArgEntities[last]
			switch last {
			case "groupId":
				// groupId can be a fixture group or a user group, so each
				// one is written down.
				want, ok = tenancyProjectGroupIDs[key+" "+ref.path]
				if !assert.True(t, ok, "%s: ref %s: add \"%s %s\" to tenancyProjectGroupIDs, as fixtureGroup or userGroup", key, ref, key, ref.path) {
					continue
				}
				usedGroupIDs[key+" "+ref.path] = true
			case "id", "ids":
				// The name "id" does not say which row it is, so the
				// field name does: deleteCue takes a cue.
				want = tenancyBareIDEntity(key)
				if _, over := tenancyBareIDOverrides[key]; over {
					usedOverrides[key] = true
				}
				if nested, over := tenancyNestedBareIDOverrides[key+" "+ref.path]; over {
					usedNested[key+" "+ref.path] = true
					want, ok = nested, true
					break
				}
				if !assert.NotEmpty(t, want, "%s: ref %s: the field name names no entity, or two side by side; add %s to tenancyBareIDOverrides", key, ref, key) {
					continue
				}
				ok = true
				// Inside an input object the input type says better which
				// row the id is, so it must agree with the field name.
				if parent != "" && !assert.Equal(t, want, tenancyBareIDEntityFromType(parent),
					"%s: ref %s: the input type %s does not name a %s; add \"%s %s\" to tenancyNestedBareIDOverrides",
					key, ref, parent, want, key, ref.path) {
					continue
				}
			}
			if !assert.True(t, ok, "%s: ref %s: add %s to tenancyArgEntities", key, ref, last) {
				continue
			}
			assert.Equal(t, want, ref.entity, "%s: ref %s should name a %s", key, ref, want)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(tenancyBareIDOverrides)) {
		assert.True(t, usedOverrides[key], "tenancyBareIDOverrides entry %q is not used by a bare id or ids ref; remove it", key)
		assert.NotEqual(t, tenancyBareIDEntityFromName(key), tenancyBareIDOverrides[key],
			"tenancyBareIDOverrides entry %q is the same as the field name gives; remove it", key)
	}
	for _, key := range slices.Sorted(maps.Keys(tenancyNestedBareIDOverrides)) {
		assert.True(t, usedNested[key], "tenancyNestedBareIDOverrides entry %q is not used by a nested bare id or ids ref; remove it", key)
	}
	for _, key := range slices.Sorted(maps.Keys(tenancyProjectGroupIDs)) {
		assert.True(t, usedGroupIDs[key], "tenancyProjectGroupIDs entry %q is not used by a groupId ref in a project(...) line; remove it", key)
	}
	assert.Equal(t, []string{"Mutation.updateProject userGroup:input.groupId"}, userGroupRefs,
		"userGroup is only for Mutation.updateProject's input.groupId")
}

// TestTenancy_OnlyProjectFieldsTakeProjectRows fails when a field outside the
// project(...) class takes the ID of a row that belongs to a project, or a
// bare id, ids, groupId or unknown ID name that is not listed in
// tenancyNotProjectRows. Such a field
// needs a project(...) line, or the later change would add no project check
// for it.
func TestTenancy_OnlyProjectFieldsTakeProjectRows(t *testing.T) {
	classes := readTenancyGolden(t)
	schema := authGateSchema()
	fields := rootFieldsByKey(schema)
	used := make(map[string]bool)

	for _, key := range slices.Sorted(maps.Keys(classes)) {
		def := fields[key]
		if def == nil || classes[key].name == tenancyProject {
			continue
		}
		var paths []string
		candidates := append(tenancyProjectScopedPaths(schema, def), tenancyBareIDPaths(schema, def)...)
		candidates = append(candidates, tenancyOtherIDPaths(schema, def)...)
		for _, path := range candidates {
			if tenancyNotProjectRows[key+" "+path] {
				used[key+" "+path] = true
				continue
			}
			paths = append(paths, path)
		}
		assert.Empty(t, paths,
			"%s is %s but takes project rows; class it project(...), or add it to tenancyNotProjectRows if the name means something else",
			key, classes[key].name)
	}
	for _, entry := range slices.Sorted(maps.Keys(tenancyNotProjectRows)) {
		assert.True(t, used[entry], "tenancyNotProjectRows entry %q is not needed; remove it", entry)
	}
}

// TestTenancy_IDArgsAreTypedID fails when an argument named like a row ID is
// not typed ID. tenancyIDPaths would not see it, so no ref would be required.
func TestTenancy_IDArgsAreTypedID(t *testing.T) {
	schema := authGateSchema()
	fields := rootFieldsByKey(schema)
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		assert.Empty(t, tenancyMistypedIDPaths(schema, fields[key]),
			"%s: type these arguments as ID", key)
	}
}

// TestTenancy_ArgPathHelpers checks the path helpers on a small schema that
// has the mistakes the real schema must not have.
func TestTenancy_ArgPathHelpers(t *testing.T) {
	schema, err := gqlparser.LoadSchema(&ast.Source{Name: "tenancy_test.graphql", Input: `
		input Filter { lookId: String, usesFixture: ID, note: String, inner: Filter }
		input OtherFilter { groupId: ID, invitationId: ID }
		type Query {
			probe(id: ID!, effectId: ID, lookIds: [String!], ssid: String, filter: Filter, modeId: ID, groupId: ID): Boolean
			other(id: ID, userId: ID, deviceId: ID, effectChannelId: ID, lookId: ID, filter: OtherFilter): Boolean
		}`})
	require.NoError(t, err)
	def := schema.Query.Fields.ForName("probe")
	require.NotNil(t, def)

	assert.Equal(t, map[string]string{
		"id": "", "effectId": "", "filter.usesFixture": "Filter", "modeId": "", "groupId": "",
	}, tenancyIDPaths(schema, def))
	assert.Equal(t, []string{"filter.lookId", "lookIds"}, tenancyMistypedIDPaths(schema, def))
	assert.Equal(t, []string{"effectId", "filter.usesFixture"}, tenancyProjectScopedPaths(schema, def))
	assert.Equal(t, []string{"id"}, tenancyBareIDPaths(schema, def))
	assert.Equal(t, []string{"groupId"}, tenancyOtherIDPaths(schema, def))

	other := schema.Query.Fields.ForName("other")
	require.NotNil(t, other)
	assert.Equal(t, []string{"effectChannelId", "filter.groupId"}, tenancyOtherIDPaths(schema, other))

	assert.Equal(t, []string{"filter.inner"}, tenancyRecursiveArgPaths(schema, def))
	assert.Empty(t, tenancyRecursiveArgPaths(schema, other))
}

// TestTenancy_NoRecursiveInputArgs fails when a root field's arguments reach
// an input object that holds itself. The path helpers stop there, so an ID
// below it would need no ref. Decide how such IDs are checked before adding
// one.
func TestTenancy_NoRecursiveInputArgs(t *testing.T) {
	schema := authGateSchema()
	fields := rootFieldsByKey(schema)
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		assert.Empty(t, tenancyRecursiveArgPaths(schema, fields[key]),
			"%s: an input object holds itself here, so IDs below it are not checked", key)
	}
}

func TestTenancy_LooksLikeIDName(t *testing.T) {
	for name, want := range map[string]bool{
		"id": true, "ids": true, "usesFixture": true,
		"lookId": true, "lookIds": true, "projectID": true, "cueIDs": true,
		"ssid": false, "connectToSSID": false, "networkSSIDs": false,
		"note": false, "valid": false,
	} {
		assert.Equal(t, want, looksLikeIDName(name), name)
	}
}
