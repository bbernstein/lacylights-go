package version

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	oldRunUpdate = "#!/bin/bash\n# old run-update\n"
	oldRepos     = "#!/bin/bash\n# old update-repos\n"
	newPlatform  = "#!/bin/bash\n# new update-platform\n"
	newRepos     = "#!/bin/bash\n# new update-repos\n"
	newRunUpdate = "#!/bin/bash\n# supports: lacylights-rpi\n"

	distPrefix   = "https://dist.lacylights.com/releases/rpi/"
	artifactName = "lacylights-rpi-0.2.23.tar.gz"
)

type tarEntry struct {
	name     string
	body     string
	typeflag byte
}

func releaseEntries() []tarEntry {
	return []tarEntry{
		{name: "./VERSION", body: "0.2.23\n"},
		{name: "./scripts/run-update.sh", body: newRunUpdate},
		{name: "./scripts/update-repos.sh", body: newRepos},
		{name: "./scripts/update-platform.sh", body: newPlatform},
		{name: "./scripts/unrelated.sh", body: "#!/bin/bash\n"},
	}
}

// withEntry returns the release entries with one replaced, or dropped when e is nil.
func withEntry(name string, e *tarEntry) []tarEntry {
	var out []tarEntry
	for _, entry := range releaseEntries() {
		if entry.name != name {
			out = append(out, entry)
		} else if e != nil {
			out = append(out, *e)
		}
	}
	return out
}

func buildArchive(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: 0o755, Typeflag: e.typeflag, Size: int64(len(e.body))}
		if e.typeflag == 0 {
			hdr.Typeflag = tar.TypeReg
		}
		if hdr.Typeflag == tar.TypeSymlink {
			hdr.Linkname, hdr.Size = e.body, 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Size > 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// rewriteTransport sends every request, whatever its scheme and host, to the
// test server, so that a missing URL check shows up as a successful download.
type rewriteTransport struct{ server *url.URL }

func (rt rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme, clone.URL.Host, clone.Host = rt.server.Scheme, rt.server.Host, ""
	resp, err := http.DefaultTransport.RoundTrip(clone)
	if resp != nil {
		resp.Request = req
	}
	return resp, err
}

// platformEnv is a fake Pi: files under a temporary directory, a fake command
// runner, a fake distribution server and a fake clock.
type platformEnv struct {
	t       *testing.T
	root    string
	scripts string
	svc     *Service

	mu        sync.Mutex
	calls     []string
	renames   []string
	requests  []string
	files     map[string]string // dist path below releases/rpi/ -> body
	redirects map[string]string
	versions  map[string]repoVersionInfo
	clock     time.Time

	sudoExit    int
	pollsBefore int    // ActiveState queries that report "active"
	installs    string // written to the platform version file when the unit ends
	onUnitEnd   func() // replaces the writing of installs

	scheduled     bool   // systemd-run succeeded and the unit has not ended
	idleState     string // ActiveState of both units when nothing is scheduled
	systemctlExit int
	waitDeadlines []time.Time // context deadlines of systemctl calls while scheduled
	onSleep       func()
}

func newPlatformEnv(t *testing.T) *platformEnv {
	t.Helper()
	root := t.TempDir()
	env := &platformEnv{
		t:         t,
		root:      root,
		scripts:   filepath.Join(root, "scripts"),
		files:     map[string]string{},
		redirects: map[string]string{},
		clock:     time.Unix(1000, 0),
		installs:  "v0.2.23",
		versions: map[string]repoVersionInfo{
			"lacylights-fe": {Installed: "v1.0.0", Latest: "v1.0.0"},
			"lacylights-go": {Installed: "v1.0.0", Latest: "v1.1.0"},
		},
	}

	paths := []*string{&updateScriptPath, &runUpdateScriptPath, &frontendVersionPath,
		&backendVersionPath, &mcpVersionPath, &platformVersionPath, &platformNoticePath}
	saved := make([]string, len(paths))
	for i, p := range paths {
		saved[i] = *p
	}
	t.Cleanup(func() {
		for i, p := range paths {
			*p = saved[i]
		}
	})
	updateScriptPath = filepath.Join(env.scripts, "update-repos.sh")
	runUpdateScriptPath = filepath.Join(env.scripts, "run-update.sh")
	frontendVersionPath = filepath.Join(root, "frontend-version")
	backendVersionPath = filepath.Join(root, "backend-version")
	mcpVersionPath = filepath.Join(root, "mcp-version")
	platformVersionPath = filepath.Join(root, "platform-version")
	platformNoticePath = filepath.Join(root, "notice")

	if err := os.Mkdir(env.scripts, 0o755); err != nil {
		t.Fatal(err)
	}
	env.write(updateScriptPath, oldRepos)
	env.write(runUpdateScriptPath, oldRunUpdate)
	env.write(frontendVersionPath, "v1.0.0\n")
	env.write(backendVersionPath, "v1.0.0\n")

	server := httptest.NewServer(http.HandlerFunc(env.serve))
	t.Cleanup(server.Close)
	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	env.svc = NewService()
	env.svc.httpClient = &http.Client{Transport: rewriteTransport{serverURL}}
	env.svc.command = env.command
	env.svc.now = func() time.Time {
		env.mu.Lock()
		defer env.mu.Unlock()
		return env.clock
	}
	env.svc.sleep = func(d time.Duration) {
		env.mu.Lock()
		env.clock = env.clock.Add(d)
		hook := env.onSleep
		env.mu.Unlock()
		if hook != nil {
			hook()
		}
	}
	env.svc.rename = func(oldPath, newPath string) error {
		env.mu.Lock()
		env.renames = append(env.renames, filepath.Base(newPath))
		env.mu.Unlock()
		return os.Rename(oldPath, newPath)
	}

	env.publish("0.2.23", buildArchive(t, releaseEntries()))
	return env
}

func (env *platformEnv) write(path, content string) {
	env.t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		env.t.Fatal(err)
	}
}

func metadata(version, artifactURL, sum string) string {
	b, _ := json.Marshal(map[string]string{"version": version, "url": artifactURL, "sha256": sum})
	return string(b)
}

func sha(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// publish makes version the latest release on the fake distribution server.
func (env *platformEnv) publish(version string, archive []byte) {
	name := "lacylights-rpi-" + version + ".tar.gz"
	meta := metadata(version, distPrefix+name, sha(archive))
	env.files[name] = string(archive)
	env.files[version+".json"] = meta
	env.files["latest.json"] = meta
}

func (env *platformEnv) serve(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/releases/rpi/")
	env.mu.Lock()
	env.requests = append(env.requests, name)
	body, ok := env.files[name]
	target := env.redirects[name]
	env.mu.Unlock()
	switch {
	case target != "":
		http.Redirect(w, r, target, http.StatusFound)
	case !ok:
		http.NotFound(w, r)
	default:
		_, _ = io.WriteString(w, body)
	}
}

// command records the call and returns a shell command that replays the answer.
func (env *platformEnv) command(ctx context.Context, name string, args ...string) *exec.Cmd {
	env.mu.Lock()
	defer env.mu.Unlock()
	base := filepath.Base(name)
	env.calls = append(env.calls, strings.Join(append([]string{base}, args...), "|"))
	out, code := "", 0
	switch {
	case base == "update-repos.sh" && args[0] == "versions":
		b, _ := json.Marshal(env.versions)
		out = string(b)
	case base == "update-repos.sh" && args[0] == "available":
		out = "v0.2.24\nv0.2.23\n"
	case base == "sudo":
		code = env.sudoExit
		env.scheduled = code == 0
		if env.scheduled {
			env.idleState = "" // systemd-run only succeeds once the old unit is gone
		}
	case base == "systemctl":
		code = env.systemctlExit
		switch {
		case code != 0:
		case !env.scheduled:
			state := env.idleState
			if state == "" {
				state = "inactive"
			}
			out = "ActiveState=" + state + "\n"
		default:
			deadline, _ := ctx.Deadline()
			env.waitDeadlines = append(env.waitDeadlines, deadline)
			if env.pollsBefore > 0 {
				env.pollsBefore--
				out = "ActiveState=active\n"
				break
			}
			env.scheduled = false
			out = "ActiveState=inactive\n"
			switch {
			case env.onUnitEnd != nil:
				env.onUnitEnd()
			case env.installs != "":
				env.replaceVersionFile(env.installs)
			}
		}
	}
	return exec.CommandContext(ctx, "/bin/sh", "-c", `printf %s "$1"; exit "$2"`, "sh", out, strconv.Itoa(code))
}

func (env *platformEnv) callsWithPrefix(prefix string) []string {
	env.mu.Lock()
	defer env.mu.Unlock()
	var out []string
	for _, c := range env.calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

// snapshot reads every file in the scripts directory.
func (env *platformEnv) snapshot() map[string]string {
	env.t.Helper()
	entries, err := os.ReadDir(env.scripts)
	if err != nil {
		env.t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(env.scripts, e.Name()))
		if err != nil {
			env.t.Fatal(err)
		}
		out[e.Name()] = string(b)
	}
	return out
}

func (env *platformEnv) update(repo, version string) *UpdateResult {
	env.t.Helper()
	var v *string
	if version != "" {
		v = &version
	}
	result, err := env.svc.UpdateRepository(repo, v)
	if err != nil {
		env.t.Fatal(err)
	}
	return result
}

func platformArgs(description string, rest ...string) string {
	return strings.Join(append([]string{"sudo", "systemd-run", "--unit=lacylights-self-update",
		"--description=" + description, "--collect", "--on-active=3s",
		"--timer-property=AccuracySec=100ms", runUpdateScriptPath}, rest...), "|")
}

func rpiVersion(t *testing.T, env *platformEnv) RepositoryVersion {
	t.Helper()
	info, err := env.svc.GetSystemVersions()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range info.Repositories {
		if r.Repository == "lacylights-rpi" {
			return *r
		}
	}
	t.Fatalf("lacylights-rpi not listed: %+v", info.Repositories)
	return RepositoryVersion{}
}

func TestDetectPlatform(t *testing.T) {
	env := newPlatformEnv(t)
	check := func(want ...string) {
		t.Helper()
		if got := detectInstalledRepositories(); !reflect.DeepEqual(got, want) {
			t.Errorf("repositories = %v, want %v", got, want)
		}
	}
	check("lacylights-fe", "lacylights-rpi", "lacylights-go")
	env.write(mcpVersionPath, "v1.0.0")
	check("lacylights-fe", "lacylights-mcp", "lacylights-rpi", "lacylights-go")

	if err := os.Remove(updateScriptPath); err != nil {
		t.Fatal(err)
	}
	check("lacylights-fe", "lacylights-mcp", "lacylights-go")

	env.write(updateScriptPath, oldRepos)
	if err := os.Remove(backendVersionPath); err != nil {
		t.Fatal(err)
	}
	check("lacylights-fe", "lacylights-mcp")
}

func TestPlatformVersions_OldScripts(t *testing.T) {
	tests := []struct {
		name   string
		latest string // latest.json body; empty means not found
		want   RepositoryVersion
	}{
		{"newer release", metadata("0.2.23", "", ""), RepositoryVersion{"lacylights-rpi", "unknown", "v0.2.23", true}},
		{"compared as numbers", metadata("0.10.0", "", ""), RepositoryVersion{"lacylights-rpi", "unknown", "v0.10.0", true}},
		{"too old to bootstrap", metadata("0.2.22", "", ""), RepositoryVersion{"lacylights-rpi", "unknown", "unknown", false}},
		{"not found", "", RepositoryVersion{"lacylights-rpi", "unknown", "unknown", false}},
		{"not JSON", "<html>", RepositoryVersion{"lacylights-rpi", "unknown", "unknown", false}},
		{"not a version", metadata("soon", "", ""), RepositoryVersion{"lacylights-rpi", "unknown", "unknown", false}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newPlatformEnv(t)
			delete(env.files, "latest.json")
			if tt.latest != "" {
				env.files["latest.json"] = tt.latest
			}
			if got := rpiVersion(t, env); got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestPlatformVersions_ServerDown(t *testing.T) {
	env := newPlatformEnv(t)
	env.svc.httpClient = &http.Client{Transport: failingTransport{}}
	want := RepositoryVersion{"lacylights-rpi", "unknown", "unknown", false}
	if got := rpiVersion(t, env); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("network down")
}

func TestPlatformVersions_NewScripts(t *testing.T) {
	env := newPlatformEnv(t)
	env.versions["lacylights-rpi"] = repoVersionInfo{Installed: "v0.2.23", Latest: "v0.2.24"}
	want := RepositoryVersion{"lacylights-rpi", "v0.2.23", "v0.2.24", true}
	if got := rpiVersion(t, env); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	env.versions["lacylights-rpi"] = repoVersionInfo{Installed: "unknown", Latest: "v0.2.24"}
	if !rpiVersion(t, env).UpdateAvailable {
		t.Error("unknown installed platform with a known latest must offer an update")
	}
	if len(env.requests) != 0 {
		t.Errorf("unexpected requests: %v", env.requests)
	}
}

func TestPlatformAvailableVersions(t *testing.T) {
	env := newPlatformEnv(t)
	check := func(want []string) {
		t.Helper()
		got, err := env.svc.GetAvailableVersions("lacylights-rpi")
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("versions = %#v, want %#v", got, want)
		}
	}
	check([]string{"v0.2.23"})
	delete(env.files, "latest.json")
	check([]string{})
	if calls := env.callsWithPrefix("update-repos.sh|available"); len(calls) != 0 {
		t.Errorf("old scripts must not be asked: %v", calls)
	}
	env.write(runUpdateScriptPath, newRunUpdate)
	check([]string{"v0.2.24", "v0.2.23"})
}

func TestUpdatePlatform_RejectsOldVersions(t *testing.T) {
	for _, v := range []string{"v0.2.22", "0.1.99", "0.0.300"} {
		env := newPlatformEnv(t)
		result := env.update("lacylights-rpi", v)
		if result.Success || !strings.Contains(result.Error, "0.2.23") {
			t.Errorf("%s: got %+v", v, result)
		}
		if len(env.requests) != 0 || len(env.callsWithPrefix("sudo")) != 0 {
			t.Errorf("%s: acted on a rejected version: %v %v", v, env.requests, env.calls)
		}
	}
}

func TestUpdatePlatform_BootstrapsOldScripts(t *testing.T) {
	env := newPlatformEnv(t)
	result := env.update("lacylights-rpi", "0.2.23")
	if !result.Success || result.NewVersion != "0.2.23" {
		t.Fatalf("got %+v", result)
	}
	want := map[string]string{
		"update-platform.sh": newPlatform,
		"update-repos.sh":    newRepos,
		"run-update.sh":      newRunUpdate,
	}
	if got := env.snapshot(); !reflect.DeepEqual(got, want) {
		t.Errorf("scripts = %q, want %q", got, want)
	}
	order := []string{"update-platform.sh", "update-repos.sh", "run-update.sh"}
	if !reflect.DeepEqual(env.renames, order) {
		t.Errorf("install order = %v, want %v", env.renames, order)
	}
	for name := range want {
		info, err := os.Stat(filepath.Join(env.scripts, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o755 {
			t.Errorf("%s mode = %v", name, info.Mode().Perm())
		}
	}
	if want := []string{"0.2.23.json", artifactName}; !reflect.DeepEqual(env.requests[len(env.requests)-2:], want) {
		t.Errorf("requests = %v", env.requests)
	}
	wantSudo := []string{platformArgs("LacyLights Self-Update to 0.2.23", "lacylights-rpi", "0.2.23")}
	if got := env.callsWithPrefix("sudo"); !reflect.DeepEqual(got, wantSudo) {
		t.Errorf("sudo calls = %q, want %q", got, wantSudo)
	}
}

func TestUpdatePlatform_MissingRunUpdateIsBootstrapped(t *testing.T) {
	env := newPlatformEnv(t)
	if err := os.Remove(runUpdateScriptPath); err != nil {
		t.Fatal(err)
	}
	if result := env.update("lacylights-rpi", "v0.2.23"); !result.Success {
		t.Fatalf("got %+v", result)
	}
	if got := env.snapshot()["run-update.sh"]; got != newRunUpdate {
		t.Errorf("run-update.sh = %q", got)
	}
}

func TestUpdatePlatform_NewScriptsAreNotReplaced(t *testing.T) {
	env := newPlatformEnv(t)
	env.write(runUpdateScriptPath, newRunUpdate)
	env.installs = "v0.2.24"
	env.versions["lacylights-rpi"] = repoVersionInfo{Installed: "v0.2.23", Latest: "v0.2.24"}
	before := env.snapshot()
	result := env.update("lacylights-rpi", "")
	if !result.Success || result.NewVersion != "v0.2.24" || result.PreviousVersion != "v0.2.23" {
		t.Fatalf("got %+v", result)
	}
	if !reflect.DeepEqual(env.snapshot(), before) || len(env.requests) != 0 {
		t.Errorf("scripts were downloaded again: %v", env.requests)
	}
	wantSudo := []string{platformArgs("LacyLights Self-Update to v0.2.24", "lacylights-rpi", "v0.2.24")}
	if got := env.callsWithPrefix("sudo"); !reflect.DeepEqual(got, wantSudo) {
		t.Errorf("sudo calls = %q, want %q", got, wantSudo)
	}
}

func TestUpdatePlatform_LatestUnknown(t *testing.T) {
	env := newPlatformEnv(t)
	delete(env.files, "latest.json")
	before := env.snapshot()
	result := env.update("lacylights-rpi", "")
	if result.Success || !strings.Contains(result.Error, "latest") {
		t.Errorf("got %+v", result)
	}
	if !reflect.DeepEqual(env.snapshot(), before) || len(env.callsWithPrefix("sudo")) != 0 {
		t.Error("nothing may change when the latest version is unknown")
	}
}

func TestUpdatePlatform_BootstrapFailures(t *testing.T) {
	good := buildArchive(t, releaseEntries())
	goodURL := distPrefix + artifactName
	meta := func(artifactURL, sum string) func(*platformEnv) {
		return func(env *platformEnv) { env.files["0.2.23.json"] = metadata("0.2.23", artifactURL, sum) }
	}
	archive := func(b []byte) func(*platformEnv) {
		return func(env *platformEnv) { env.publish("0.2.23", b) }
	}
	entry := func(name string, e *tarEntry) func(*platformEnv) {
		return archive(buildArchive(t, withEntry(name, e)))
	}
	failRename := func(target string) func(*platformEnv) {
		return func(env *platformEnv) {
			rename, failed := env.svc.rename, false
			env.svc.rename = func(oldPath, newPath string) error {
				if filepath.Base(newPath) == target && !failed {
					failed = true
					return errors.New("disk full")
				}
				return rename(oldPath, newPath)
			}
		}
	}
	const platform, repos, runner = "./scripts/update-platform.sh", "./scripts/update-repos.sh", "./scripts/run-update.sh"

	tests := []struct {
		name    string
		breakIt func(*platformEnv)
		want    string
	}{
		{"metadata missing", func(env *platformEnv) { delete(env.files, "0.2.23.json") }, "404"},
		{"metadata not JSON", func(env *platformEnv) { env.files["0.2.23.json"] = "{" }, "metadata"},
		{"metadata for another version", func(env *platformEnv) {
			env.files["0.2.23.json"] = metadata("0.2.24", goodURL, sha(good))
		}, "0.2.24"},
		{"plain http", meta(strings.Replace(goodURL, "https:", "http:", 1), sha(good)), "refusing"},
		{"other host", meta("https://example.com/releases/rpi/"+artifactName, sha(good)), "refusing"},
		{"look-alike host", meta("https://dist.lacylights.com.example.com/releases/rpi/"+artifactName, sha(good)), "refusing"},
		{"redirect to other host", func(env *platformEnv) {
			env.files["moved"] = string(good)
			env.redirects[artifactName] = "https://example.com/releases/rpi/moved"
		}, "refusing"},
		{"checksum missing", meta(goodURL, ""), "SHA-256"},
		{"checksum wrong", meta(goodURL, sha([]byte("something else"))), "SHA-256"},
		{"artifact missing", func(env *platformEnv) { delete(env.files, artifactName) }, "404"},
		{"artifact too large", archive(make([]byte, maxPlatformDownload+1)), "larger than"},
		{"not a gzip file", archive([]byte("plain text")), "archive"},
		{"truncated archive", archive(good[:len(good)/2]), "archive"},
		{"platform script absent", entry(platform, nil), "update-platform.sh"},
		{"run-update absent", entry(runner, nil), "run-update.sh"},
		{"symlink", entry(repos, &tarEntry{name: repos, body: "/etc/passwd", typeflag: tar.TypeSymlink}), "update-repos.sh"},
		{"empty script", entry(repos, &tarEntry{name: repos}), "update-repos.sh"},
		{"no shebang", entry(runner, &tarEntry{name: runner, body: "echo hi\n"}), "run-update.sh"},
		{"oversized script", entry(repos, &tarEntry{name: repos, body: "#!" + strings.Repeat("x", maxScriptSize-1)}), "larger than"},
		{"run-update without the marker", entry(runner, &tarEntry{name: runner, body: oldRunUpdate}), "does not support"},
		{"marker only inside a line", entry(runner, &tarEntry{name: runner, body: "#!/bin/bash\necho '# supports: lacylights-rpi'\n"}), "does not support"},
		{"nested path only", entry(repos, &tarEntry{name: "./other/scripts/update-repos.sh", body: newRepos}), "update-repos.sh"},
		{"second install fails", failRename("update-repos.sh"), "disk full"},
		{"last install fails", failRename("run-update.sh"), "disk full"},
		{"installed script unreadable", func(env *platformEnv) {
			if err := os.Mkdir(filepath.Join(env.scripts, "update-platform.sh"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "update-platform.sh"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newPlatformEnv(t)
			tt.breakIt(env)
			before := env.scriptTree()

			result := env.update("lacylights-rpi", "v0.2.23")

			if result.Success || !strings.Contains(result.Error, tt.want) {
				t.Errorf("got %+v, want an error containing %q", result, tt.want)
			}
			if got := env.scriptTree(); !reflect.DeepEqual(got, before) {
				t.Errorf("scripts changed:\n got %q\nwant %q", got, before)
			}
			if calls := env.callsWithPrefix("sudo"); len(calls) != 0 {
				t.Errorf("update was scheduled: %v", calls)
			}
		})
	}
}

// scriptTree is snapshot that tolerates directories and includes file modes.
func (env *platformEnv) scriptTree() map[string]string {
	env.t.Helper()
	entries, err := os.ReadDir(env.scripts)
	if err != nil {
		env.t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			env.t.Fatal(err)
		}
		b, _ := os.ReadFile(filepath.Join(env.scripts, e.Name()))
		out[e.Name()] = info.Mode().String() + " " + string(b)
	}
	return out
}

func TestUpdatePlatform_Wait(t *testing.T) {
	setup := func() *platformEnv {
		env := newPlatformEnv(t)
		env.write(runUpdateScriptPath, newRunUpdate)
		env.versions["lacylights-rpi"] = repoVersionInfo{Installed: "v0.2.23", Latest: "v0.2.24"}
		env.installs = "v0.2.24"
		return env
	}

	t.Run("polls until both units are inactive", func(t *testing.T) {
		env := setup()
		env.pollsBefore = 3
		start := env.clock
		result := env.update("lacylights-rpi", "0.2.24")
		if !result.Success || result.Message != "" {
			t.Fatalf("got %+v, want success with no message", result)
		}
		if waited := env.clock.Sub(start); waited != 3*time.Second {
			t.Errorf("waited %v", waited)
		}
		last := env.callsWithPrefix("systemctl")
		want := []string{
			"systemctl|show|-p|ActiveState|lacylights-self-update.timer",
			"systemctl|show|-p|ActiveState|lacylights-self-update.service",
		}
		if !reflect.DeepEqual(last[len(last)-2:], want) {
			t.Errorf("systemctl calls = %q", last)
		}
	})

	t.Run("notice is passed through", func(t *testing.T) {
		env := setup()
		env.write(platformNoticePath, "nginx config was edited by hand\n")
		result := env.update("lacylights-rpi", "v0.2.24")
		want := "nginx config was edited by hand"
		if !result.Success || result.Message != want {
			t.Errorf("got %+v, want message %q", result, want)
		}
	})

	t.Run("blank notice is no message", func(t *testing.T) {
		env := setup()
		env.write(platformNoticePath, " \n")
		if result := env.update("lacylights-rpi", "v0.2.24"); !result.Success || result.Message != "" {
			t.Errorf("got %+v", result)
		}
	})

	t.Run("unit finished without installing", func(t *testing.T) {
		env := setup()
		env.installs = "v0.2.23"
		result := env.update("lacylights-rpi", "v0.2.24")
		if result.Success || !strings.Contains(result.Error, "/opt/lacylights/logs/update.log") {
			t.Errorf("got %+v", result)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		env := setup()
		env.pollsBefore = 1000
		start := env.clock
		result := env.update("lacylights-rpi", "v0.2.24")
		if result.Success || !strings.Contains(result.Error, "/opt/lacylights/logs/update.log") {
			t.Errorf("got %+v", result)
		}
		if waited := env.clock.Sub(start); waited != 60*time.Second {
			t.Errorf("waited %v", waited)
		}
	})

	t.Run("systemd-run fails", func(t *testing.T) {
		env := setup()
		env.sudoExit = 1
		env.write(platformVersionPath, "v0.2.24\n")
		result := env.update("lacylights-rpi", "v0.2.24")
		if result.Success || !strings.Contains(result.Error, "schedule") {
			t.Errorf("got %+v", result)
		}
		if last := env.calls[len(env.calls)-1]; !strings.HasPrefix(last, "sudo") {
			t.Errorf("waited for a unit that was never scheduled: %v", env.calls)
		}
	})
}

func TestSelfUpdateArguments(t *testing.T) {
	for _, tt := range []struct {
		version string
		want    func() string
	}{
		{"", func() string { return platformArgs("LacyLights Self-Update to latest", "lacylights-go") }},
		{"v1.1.0", func() string {
			return platformArgs("LacyLights Self-Update to v1.1.0", "lacylights-go", "v1.1.0")
		}},
	} {
		env := newPlatformEnv(t)
		if result := env.update("lacylights-go", tt.version); !result.Success {
			t.Fatalf("got %+v", result)
		}
		if got := env.callsWithPrefix("sudo"); !reflect.DeepEqual(got, []string{tt.want()}) {
			t.Errorf("sudo calls = %q, want %q", got, tt.want())
		}
	}
}

func TestUpdateAll_Platform(t *testing.T) {
	sudoRepos := func(env *platformEnv) []string {
		var repos []string
		for _, c := range env.callsWithPrefix("sudo") {
			_, args, _ := strings.Cut(c, runUpdateScriptPath+"|")
			repos = append(repos, strings.Split(args, "|")[0])
		}
		return repos
	}

	t.Run("platform finishes before go is scheduled", func(t *testing.T) {
		env := newPlatformEnv(t)
		env.pollsBefore = 2
		results, err := env.svc.UpdateAllRepositories()
		if err != nil {
			t.Fatal(err)
		}
		var order []string
		for _, r := range results {
			if !r.Success {
				t.Errorf("failed: %+v", r)
			}
			order = append(order, r.Repository)
		}
		if want := []string{"lacylights-fe", "lacylights-rpi", "lacylights-go"}; !reflect.DeepEqual(order, want) {
			t.Errorf("order = %v", order)
		}
		var steps []string
		for _, c := range env.calls {
			switch {
			case strings.HasPrefix(c, "update-repos.sh|update|"):
				steps = append(steps, "fe")
			case strings.HasPrefix(c, "systemctl"):
				if len(steps) == 0 || steps[len(steps)-1] != "units" {
					steps = append(steps, "units")
				}
			case strings.HasPrefix(c, "sudo") && strings.Contains(c, "|lacylights-rpi|"):
				steps = append(steps, "platform")
			case strings.HasPrefix(c, "sudo"):
				steps = append(steps, "go")
			}
		}
		if want := []string{"fe", "units", "platform", "units", "go"}; !reflect.DeepEqual(steps, want) {
			t.Errorf("steps = %v, want %v", steps, want)
		}
	})

	t.Run("a failed platform update does not block go", func(t *testing.T) {
		env := newPlatformEnv(t)
		env.installs = ""
		if _, err := env.svc.UpdateAllRepositories(); err != nil {
			t.Fatal(err)
		}
		if want := []string{"lacylights-rpi", "lacylights-go"}; !reflect.DeepEqual(sudoRepos(env), want) {
			t.Errorf("scheduled = %v", sudoRepos(env))
		}
	})

	t.Run("go waits for a later attempt when the platform is still running", func(t *testing.T) {
		env := newPlatformEnv(t)
		env.pollsBefore = 1000
		results, err := env.svc.UpdateAllRepositories()
		if err != nil {
			t.Fatal(err)
		}
		last := results[len(results)-1]
		if last.Repository != "lacylights-go" || last.Success || !strings.Contains(last.Error, "still running") {
			t.Errorf("got %+v", last)
		}
		if want := []string{"lacylights-rpi"}; !reflect.DeepEqual(sudoRepos(env), want) {
			t.Errorf("scheduled = %v", sudoRepos(env))
		}
	})
}

func TestUpdate_OnlyOneAtATime(t *testing.T) {
	env := newPlatformEnv(t)
	env.pollsBefore = 1
	entered, release := make(chan struct{}), make(chan struct{})
	env.onSleep = func() {
		close(entered)
		<-release
	}
	first := make(chan *UpdateResult)
	go func() {
		v := "v0.2.23"
		result, _ := env.svc.UpdateRepository("lacylights-rpi", &v)
		first <- result
	}()
	<-entered

	for _, repo := range []string{"lacylights-rpi", "lacylights-go"} {
		if result := env.update(repo, "v0.2.23"); result.Success || result.Error != "an update is already running" {
			t.Errorf("%s: got %+v", repo, result)
		}
	}
	all, err := env.svc.UpdateAllRepositories()
	if err != nil || len(all) != 1 || all[0].Error != "an update is already running" {
		t.Errorf("update all: got %+v, %v", all, err)
	}
	close(release)
	if result := <-first; !result.Success {
		t.Errorf("first update: %+v", result)
	}
	if calls := env.callsWithPrefix("sudo"); len(calls) != 1 {
		t.Errorf("sudo calls = %v", calls)
	}
	if result := env.update("lacylights-go", ""); !result.Success {
		t.Errorf("after the first finished: %+v", result)
	}
}

func TestUpdatePlatform_ScriptAtSizeLimit(t *testing.T) {
	env := newPlatformEnv(t)
	const repos = "./scripts/update-repos.sh"
	body := "#!" + strings.Repeat("x", maxScriptSize-2)
	env.publish("0.2.23", buildArchive(t, withEntry(repos, &tarEntry{name: repos, body: body})))
	if result := env.update("lacylights-rpi", "v0.2.23"); !result.Success {
		t.Fatalf("got %+v", result.Error)
	}
}

func assertStillRunning(t *testing.T, result *UpdateResult) {
	t.Helper()
	if result.Success || !strings.Contains(result.Error, "still running") {
		t.Errorf("%s: got %+v, want a still running error", result.Repository, result)
	}
}

func TestUpdateAll_TwiceWhileThePlatformIsStillRunning(t *testing.T) {
	env := newPlatformEnv(t)
	env.pollsBefore = 1000
	for i := 0; i < 2; i++ {
		results, err := env.svc.UpdateAllRepositories()
		if err != nil {
			t.Fatal(err)
		}
		if len(results) != 3 {
			t.Fatalf("got %d results", len(results))
		}
		assertStillRunning(t, results[2])
		if i == 1 {
			assertStillRunning(t, results[1])
		}
	}
	if calls := env.callsWithPrefix("sudo"); len(calls) != 1 {
		t.Errorf("sudo calls = %v", calls)
	}
}

func TestUpdate_WhileAUnitIsNotInactive(t *testing.T) {
	for _, state := range []string{"active", "activating", "deactivating"} {
		for _, repo := range []string{"lacylights-go", "lacylights-rpi"} {
			env := newPlatformEnv(t)
			env.idleState = state
			before := env.snapshot()
			assertStillRunning(t, env.update(repo, "v0.2.23"))
			if calls := env.callsWithPrefix("sudo"); len(calls) != 0 {
				t.Errorf("%s %s: scheduled %v", repo, state, calls)
			}
			if !reflect.DeepEqual(env.snapshot(), before) {
				t.Errorf("%s %s: scripts changed", repo, state)
			}
		}
	}
}

func TestUpdate_ServiceActiveWithTimerGone(t *testing.T) {
	env := newPlatformEnv(t)
	command := env.svc.command
	env.svc.command = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "systemctl" && strings.HasSuffix(args[len(args)-1], ".service") {
			return exec.CommandContext(ctx, "/bin/echo", "ActiveState=active")
		}
		return command(ctx, name, args...)
	}
	assertStillRunning(t, env.update("lacylights-go", ""))
}

func TestUpdate_FailedUnit(t *testing.T) {
	const hint = "restarting the Pi clears it"

	t.Run("is not running", func(t *testing.T) {
		for _, repo := range []string{"lacylights-go", "lacylights-rpi"} {
			env := newPlatformEnv(t)
			env.idleState = "failed"
			if result := env.update(repo, "v0.2.23"); !result.Success {
				t.Errorf("%s: got %+v", repo, result)
			}
		}
	})

	t.Run("is explained when scheduling the platform fails", func(t *testing.T) {
		env := newPlatformEnv(t)
		env.idleState, env.sudoExit = "failed", 1
		result := env.update("lacylights-rpi", "v0.2.23")
		if result.Success || !strings.Contains(result.Error, hint) {
			t.Errorf("got %+v", result)
		}
	})

	t.Run("is not mentioned otherwise", func(t *testing.T) {
		env := newPlatformEnv(t)
		env.sudoExit = 1
		if result := env.update("lacylights-rpi", "v0.2.23"); strings.Contains(result.Error, hint) {
			t.Errorf("got %+v", result)
		}
	})
}

func captureLog(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &buf
}

func TestUpdate_SystemctlFails(t *testing.T) {
	t.Run("does not block the backend update", func(t *testing.T) {
		env := newPlatformEnv(t)
		env.systemctlExit = 1
		logged := captureLog(t)
		if result := env.update("lacylights-go", ""); !result.Success {
			t.Errorf("got %+v", result)
		}
		if !strings.Contains(logged.String(), "failed to read the state of lacylights-self-update.timer") {
			t.Errorf("not logged: %s", logged)
		}
	})

	t.Run("is logged once per wait", func(t *testing.T) {
		env := newPlatformEnv(t)
		env.systemctlExit = 1
		logged := captureLog(t)
		if result := env.update("lacylights-rpi", "v0.2.23"); result.Success {
			t.Errorf("got %+v", result)
		}
		// once for the check before scheduling, once for the wait
		if n := strings.Count(logged.String(), "failed to read the state"); n != 2 {
			t.Errorf("logged %d times:\n%s", n, logged)
		}
	})
}

func TestUpdatePlatform_WaitDeadlineBoundsSystemctl(t *testing.T) {
	env := newPlatformEnv(t)
	env.pollsBefore = 2
	env.svc.waitTimeout = 5 * time.Second
	start := time.Now()
	if result := env.update("lacylights-rpi", "v0.2.23"); !result.Success {
		t.Fatalf("got %+v", result)
	}
	if len(env.waitDeadlines) == 0 {
		t.Fatal("no systemctl calls while waiting")
	}
	for _, deadline := range env.waitDeadlines {
		if deadline.IsZero() || deadline.After(start.Add(6*time.Second)) {
			t.Errorf("deadline %v is not bounded by the wait", deadline.Sub(start))
		}
	}
}

func TestUpdate_OtherComponentsDoNotLookUpThePlatform(t *testing.T) {
	env := newPlatformEnv(t)
	for _, repo := range []string{"lacylights-fe", "lacylights-go"} {
		if result := env.update(repo, ""); !result.Success {
			t.Errorf("%s: %+v", repo, result)
		}
	}
	if len(env.requests) != 0 {
		t.Errorf("requests = %v", env.requests)
	}
}

// replaceVersionFile writes the version file as update-platform.sh does.
func (env *platformEnv) replaceVersionFile(version string) {
	temp := platformVersionPath + ".tmp"
	env.write(temp, version+"\n")
	if err := os.Rename(temp, platformVersionPath); err != nil {
		env.t.Error(err)
	}
}

func TestUpdatePlatform_VersionAlreadyRecorded(t *testing.T) {
	const notice = "nginx config was edited by hand"
	recorded := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	setup := func(t *testing.T) *platformEnv {
		env := newPlatformEnv(t)
		env.write(runUpdateScriptPath, newRunUpdate)
		env.write(platformVersionPath, "v0.2.24\n")
		env.write(platformNoticePath, notice+"\n")
		env.installs = "v0.2.24"
		if err := os.Chtimes(platformVersionPath, recorded, recorded); err != nil {
			t.Fatal(err)
		}
		return env
	}
	chtimes := func(t *testing.T, when time.Time) {
		if err := os.Chtimes(platformVersionPath, when, when); err != nil {
			t.Error(err)
		}
	}
	succeeded := func(t *testing.T, result *UpdateResult) {
		t.Helper()
		if !result.Success || result.Message != notice {
			t.Errorf("got %+v, want success with the notice", result)
		}
	}

	t.Run("a run that installs nothing fails", func(t *testing.T) {
		env := setup(t)
		env.installs = ""
		result := env.update("lacylights-rpi", "v0.2.24")
		if result.Success || result.Message != "" || result.NewVersion != "" ||
			!strings.HasPrefix(result.Error, "The platform update failed; see ") {
			t.Errorf("got %+v", result)
		}
	})

	t.Run("a run that rewrites the same version succeeds", func(t *testing.T) {
		succeeded(t, setup(t).update("lacylights-rpi", "v0.2.24"))
	})

	t.Run("a new file with the old time counts", func(t *testing.T) {
		env := setup(t)
		env.onUnitEnd = func() {
			temp := platformVersionPath + ".tmp"
			env.write(temp, "v0.2.24\n")
			if err := os.Chtimes(temp, recorded, recorded); err != nil {
				t.Error(err)
			}
			if err := os.Rename(temp, platformVersionPath); err != nil {
				t.Error(err)
			}
		}
		succeeded(t, env.update("lacylights-rpi", "v0.2.24"))
	})

	t.Run("an earlier time on the same file counts", func(t *testing.T) {
		env := setup(t)
		env.onUnitEnd = func() { chtimes(t, recorded.Add(-time.Hour)) }
		succeeded(t, env.update("lacylights-rpi", "v0.2.24"))
	})

	t.Run("first install", func(t *testing.T) {
		env := setup(t)
		if err := os.Remove(platformVersionPath); err != nil {
			t.Fatal(err)
		}
		succeeded(t, env.update("lacylights-rpi", "v0.2.24"))
	})
}

func TestUpdatePlatform_WaitEndsAfterTheInstall(t *testing.T) {
	const notice = "nginx config was edited by hand"
	// installs while waiting, without the unit ever being seen to end
	setup := func(t *testing.T) *platformEnv {
		env := newPlatformEnv(t)
		env.write(platformNoticePath, notice+"\n")
		env.installs = ""
		env.onSleep = func() { env.replaceVersionFile("v0.2.23") }
		return env
	}
	updateAll := func(t *testing.T, env *platformEnv) {
		t.Helper()
		results, err := env.svc.UpdateAllRepositories()
		if err != nil || len(results) != 3 {
			t.Fatalf("got %v, %v", results, err)
		}
		platform, backend := results[1], results[2]
		if !platform.Success || platform.Message != notice || platform.stillRunning || platform.NewVersion != "v0.2.23" {
			t.Errorf("platform: got %+v", platform)
		}
		if !backend.Success {
			t.Errorf("backend: got %+v", backend)
		}
		if calls := env.callsWithPrefix("sudo"); len(calls) != 2 {
			t.Errorf("sudo calls = %v", calls)
		}
	}

	t.Run("timeout", func(t *testing.T) {
		env := setup(t)
		env.pollsBefore = 61 // every poll of the wait; gone by the backend's check
		updateAll(t, env)
	})

	t.Run("systemctl fails throughout", func(t *testing.T) {
		env := setup(t)
		env.systemctlExit = 1
		updateAll(t, env)
	})

	t.Run("timeout without a new version file", func(t *testing.T) {
		env := newPlatformEnv(t)
		env.write(platformVersionPath, "v0.2.23\n")
		env.write(platformNoticePath, notice+"\n")
		env.pollsBefore = 1000
		results, err := env.svc.UpdateAllRepositories()
		if err != nil || len(results) != 3 {
			t.Fatalf("got %v, %v", results, err)
		}
		platform := results[1]
		if platform.Success || platform.Message != "" || !platform.stillRunning ||
			!strings.Contains(platform.Error, "did not finish in time") {
			t.Errorf("platform: got %+v", platform)
		}
		assertStillRunning(t, results[2])
		if calls := env.callsWithPrefix("sudo"); len(calls) != 1 {
			t.Errorf("sudo calls = %v", calls)
		}
	})
}

// The wait's own context has expired in real time by the time of the last poll.
func TestUpdatePlatform_LastPollIsNotCutShort(t *testing.T) {
	env := newPlatformEnv(t)
	env.write(runUpdateScriptPath, newRunUpdate)
	env.versions["lacylights-rpi"] = repoVersionInfo{Installed: "v0.2.22", Latest: "v0.2.23"}
	env.svc.waitTimeout, env.svc.pollInterval = 200*time.Millisecond, 200*time.Millisecond
	env.onSleep = func() { time.Sleep(300 * time.Millisecond) }
	env.pollsBefore = 1
	env.installs = ""
	result := env.update("lacylights-rpi", "v0.2.23")
	if result.stillRunning || !strings.Contains(result.Error, "The platform update failed") {
		t.Errorf("got %+v, want the unit to be seen as gone", result)
	}
}

func TestUpdatePlatform_FailedRestoreLeavesNoTempFile(t *testing.T) {
	env := newPlatformEnv(t)
	env.write(filepath.Join(env.scripts, "update-platform.sh"), "#!/bin/bash\n# old platform\n")
	renames := 0
	env.svc.rename = func(oldPath, newPath string) error {
		if renames++; renames > 1 {
			return errors.New("disk full")
		}
		return os.Rename(oldPath, newPath)
	}
	if result := env.update("lacylights-rpi", "v0.2.23"); result.Success {
		t.Fatalf("got %+v", result)
	}
	if renames != 3 {
		t.Fatalf("renames = %d, want the install, the failure and the restore", renames)
	}
	for name := range env.snapshot() {
		if strings.Contains(name, ".tmp-") {
			t.Errorf("left behind: %s", name)
		}
	}
}
