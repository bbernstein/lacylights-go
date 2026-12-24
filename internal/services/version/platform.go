package version

// The platform component (lacylights-rpi) is the Raspberry Pi's update scripts
// and web server configuration. A root script installs it; this file schedules
// that script and, on a Pi whose installed scripts predate it, installs the
// new scripts first.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	platformRepository  = "lacylights-rpi"
	platformDistHost    = "dist.lacylights.com"
	platformDistBaseURL = "https://" + platformDistHost + "/releases/rpi"

	// minPlatformVersion is the first release that can be installed this way.
	minPlatformVersion = "0.2.23"
	// platformSupportMarker is a line in run-update.sh when it accepts the platform.
	platformSupportMarker = "# supports: lacylights-rpi"

	updateUnitName     = "lacylights-self-update"
	updateStillRunning = "an update is still running; try again when it has finished"

	maxPlatformDownload     = 20 << 20
	maxScriptSize           = 1 << 20
	platformDownloadTimeout = 30 * time.Second
	platformLatestTimeout   = 10 * time.Second
	systemCommandTimeout    = 30 * time.Second
	lastPollTimeout         = 5 * time.Second
)

// bootstrapScripts are installed in this order. run-update.sh is last because it
// holds the marker that says the others are in place.
var bootstrapScripts = []string{"update-platform.sh", "update-repos.sh", "run-update.sh"}

// platformRelease is the distribution server's description of one release.
type platformRelease struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
}

// selfUpdateArgs builds the sudo arguments that schedule run-update.sh. The
// sudoers rule matches this argument string, so the order must not change.
// --collect lets the unit name be used again after a failed run.
func selfUpdateArgs(repository, targetVersion string) []string {
	args := []string{
		"systemd-run",
		"--unit=" + updateUnitName,
		"--description=LacyLights Self-Update to " + targetVersion,
		"--collect",
		"--on-active=3s",
		"--timer-property=AccuracySec=100ms",
		runUpdateScriptPath,
		repository,
	}
	if targetVersion != "latest" {
		args = append(args, targetVersion)
	}
	return args
}

// atLeastMinPlatformVersion compares major, minor and patch as numbers.
func atLeastMinPlatformVersion(version string) bool {
	numbers := func(v string) []int {
		m := semverPattern.FindStringSubmatch(v)
		if m == nil {
			return nil
		}
		out := make([]int, 3)
		for i := range out {
			out[i], _ = strconv.Atoi(m[i+1]) // digits only; overflow saturates
		}
		return out
	}
	got := numbers(version)
	return got != nil && slices.Compare(got, numbers(minPlatformVersion)) >= 0
}

// platformUpdateAvailable differs from isUpdateAvailable in one way: a Pi that
// has never installed the platform has no version, and should be offered it.
func platformUpdateAvailable(installed, latest string) bool {
	if latest == "" || latest == "unknown" {
		return false
	}
	return installed == "unknown" || installed == "" || isUpdateAvailable(installed, latest)
}

// platformScriptsSupported reports whether the installed run-update.sh accepts
// the platform repository.
func platformScriptsSupported() (bool, error) {
	content, err := os.ReadFile(runUpdateScriptPath)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return hasSupportMarker(content), nil
}

// hasSupportMarker reports whether a run-update.sh has the marker as a line.
func hasSupportMarker(runUpdate []byte) bool {
	return slices.Contains(strings.Split(string(runUpdate), "\n"), platformSupportMarker)
}

func checkDistURL(u *url.URL) error {
	if u.Scheme != "https" || u.Host != platformDistHost {
		return fmt.Errorf("refusing to download from %s: only https://%s is allowed", u.Redacted(), platformDistHost)
	}
	return nil
}

// download fetches a file from the distribution server, with a size limit.
func (s *Service) download(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if err := checkDistURL(req.URL); err != nil {
		return nil, err
	}

	client := *s.httpClient
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		return checkDistURL(next.URL)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download of %s failed: %s", rawURL, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPlatformDownload+1))
	if err != nil {
		return nil, fmt.Errorf("download of %s failed: %w", rawURL, err)
	}
	if len(body) > maxPlatformDownload {
		return nil, fmt.Errorf("download of %s is larger than %d bytes", rawURL, maxPlatformDownload)
	}
	return body, nil
}

// release reads release metadata; name is "latest" or a version without "v".
func (s *Service) release(ctx context.Context, name string) (*platformRelease, error) {
	body, err := s.download(ctx, s.distBaseURL+"/"+name+".json")
	if err != nil {
		return nil, err
	}
	var release platformRelease
	if err := json.Unmarshal(body, &release); err != nil {
		return nil, fmt.Errorf("invalid release metadata: %w", err)
	}
	return &release, nil
}

// latestPlatformVersion asks the distribution server, for installed scripts that
// do not report the platform. It returns "unknown" rather than an error so that
// the other components are still listed.
func (s *Service) latestPlatformVersion() string {
	ctx, cancel := context.WithTimeout(context.Background(), platformLatestTimeout)
	defer cancel()

	release, err := s.release(ctx, "latest")
	if err != nil {
		log.Printf("Failed to get the latest platform version: %v", err)
		return "unknown"
	}
	if !atLeastMinPlatformVersion(release.Version) {
		return "unknown"
	}
	return "v" + strings.TrimPrefix(release.Version, "v")
}

// bootstrapPlatform installs the update scripts from a release. Nothing is
// replaced unless the whole package checks out.
func (s *Service) bootstrapPlatform(version string) error {
	ctx, cancel := context.WithTimeout(context.Background(), platformDownloadTimeout)
	defer cancel()

	version = strings.TrimPrefix(version, "v")
	release, err := s.release(ctx, version)
	if err != nil {
		return err
	}
	if release.Version != version {
		return fmt.Errorf("release metadata is for version %s, not %s", release.Version, version)
	}
	want, err := hex.DecodeString(release.SHA256)
	if err != nil || len(want) != sha256.Size {
		return errors.New("release metadata has no valid SHA-256")
	}
	archive, err := s.download(ctx, release.URL)
	if err != nil {
		return err
	}
	if got := sha256.Sum256(archive); !bytes.Equal(got[:], want) {
		return errors.New("SHA-256 of the downloaded package does not match the release")
	}
	scripts, err := readBootstrapScripts(archive)
	if err != nil {
		return err
	}
	return s.installScripts(filepath.Dir(runUpdateScriptPath), scripts)
}

// readBootstrapScripts returns the contents of the bootstrap scripts, by name.
// Nothing is extracted to disk.
func readBootstrapScripts(archive []byte) (map[string][]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("invalid release archive: %w", err)
	}
	reader := tar.NewReader(gz)
	scripts := map[string][]byte{}
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("invalid release archive: %w", err)
		}
		dir, name := path.Split(path.Clean(header.Name))
		if dir != "scripts/" || !slices.Contains(bootstrapScripts, name) {
			continue
		}
		if header.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("release package: %s is not a regular file", name)
		}
		if scripts[name], err = io.ReadAll(io.LimitReader(reader, maxScriptSize+1)); err != nil {
			return nil, fmt.Errorf("invalid release archive: %w", err)
		}
		if len(scripts[name]) > maxScriptSize {
			return nil, fmt.Errorf("release package: %s is larger than %d bytes", name, maxScriptSize)
		}
	}
	for _, name := range bootstrapScripts {
		if !bytes.HasPrefix(scripts[name], []byte("#!")) {
			return nil, fmt.Errorf("release package has no usable scripts/%s", name)
		}
	}
	// Without it the working scripts would be replaced, and again on each retry
	if !hasSupportMarker(scripts["run-update.sh"]) {
		return nil, fmt.Errorf("release package: scripts/run-update.sh does not support %s", platformRepository)
	}
	return scripts, nil
}

// installScripts replaces each bootstrap script by rename. If one fails, the
// ones already replaced are put back.
func (s *Service) installScripts(dir string, scripts map[string][]byte) error {
	type installed struct {
		content []byte
		mode    fs.FileMode
		existed bool
	}
	previous := map[string]installed{}
	staged := map[string]string{}
	defer func() {
		for _, temp := range staged {
			_ = os.Remove(temp) // already gone if it was renamed
		}
	}()

	for _, name := range bootstrapScripts {
		dest := filepath.Join(dir, name)
		info, err := os.Stat(dest)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return err
		default:
			content, err := os.ReadFile(dest)
			if err != nil {
				return err
			}
			previous[name] = installed{content: content, mode: info.Mode().Perm(), existed: true}
		}
		if staged[name], err = stageFile(dir, name, scripts[name], 0o755); err != nil {
			return err
		}
	}

	for i, name := range bootstrapScripts {
		err := s.rename(staged[name], filepath.Join(dir, name))
		if err == nil {
			continue
		}
		for _, done := range bootstrapScripts[:i] {
			dest := filepath.Join(dir, done)
			old := previous[done]
			if !old.existed {
				if rmErr := os.Remove(dest); rmErr != nil {
					log.Printf("Failed to remove %s: %v", dest, rmErr)
				}
				continue
			}
			temp, restoreErr := stageFile(dir, done, old.content, old.mode)
			if restoreErr == nil {
				if restoreErr = s.rename(temp, dest); restoreErr != nil {
					_ = os.Remove(temp)
				}
			}
			if restoreErr != nil {
				log.Printf("Failed to restore %s: %v", dest, restoreErr)
			}
		}
		return fmt.Errorf("failed to install %s: %w", name, err)
	}
	return nil
}

// stageFile writes a temporary file next to its destination. /tmp is private to
// the service, and a rename only works within one filesystem.
func stageFile(dir, name string, content []byte, mode fs.FileMode) (string, error) {
	file, err := os.CreateTemp(dir, "."+name+".tmp-*")
	if err != nil {
		return "", err
	}
	_, err = file.Write(content)
	err = errors.Join(err, file.Chmod(mode), file.Sync(), file.Close())
	if err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

// updatePlatform installs a platform release and waits for the result. Unlike
// the backend's own update it does not restart this process.
func (s *Service) updatePlatform(targetVersion, previousVersion string) *UpdateResult {
	result := &UpdateResult{Repository: platformRepository, PreviousVersion: previousVersion}

	running, failed := s.checkUpdateUnit()
	if running {
		result.stillRunning = true
		result.Error = updateStillRunning
		return result
	}

	supported, err := platformScriptsSupported()
	if err == nil && !supported {
		log.Printf("Installing platform update scripts from release %s", targetVersion)
		err = s.bootstrapPlatform(targetVersion)
	}
	if err != nil {
		log.Printf("Failed to prepare the platform update: %v", err)
		result.Error = fmt.Sprintf("Failed to prepare the platform update: %v", err)
		return result
	}

	// The version alone does not show that this run succeeded: the file may
	// already hold the target, when the platform is current or is redone. Every
	// successful run replaces the file and a failed one leaves it alone.
	before, beforeErr := os.Stat(platformVersionPath)

	// Waiting for systemd-run means the timer exists before its state is read.
	ctx, cancel := context.WithTimeout(context.Background(), systemCommandTimeout)
	defer cancel()
	log.Printf("Starting %s update to %s", platformRepository, targetVersion)
	output, err := s.command(ctx, "sudo", selfUpdateArgs(platformRepository, targetVersion)...).CombinedOutput()
	if err != nil {
		log.Printf("Failed to schedule platform update: %v\nFull output: %s", err, output)
		result.Error = fmt.Sprintf("Failed to schedule update: %v", err)
		if failed {
			result.Error += ". An earlier update is left in a failed state; restarting the Pi clears it."
		}
		return result
	}

	// The install is checked even if the unit was never seen to go away, as
	// when systemctl keeps failing
	finished := s.waitForUpdateUnit()
	if !platformInstalled(before, beforeErr, targetVersion) {
		if !finished {
			result.stillRunning = true
			result.Error = "The platform update did not finish in time; see " + UpdateLogPath
			return result
		}
		result.Error = "The platform update failed; see " + UpdateLogPath
		return result
	}

	result.Success = true
	result.NewVersion = targetVersion
	// Message is only the notice: the page stays open to show a non-empty one
	if notice, err := os.ReadFile(platformNoticePath); err == nil {
		result.Message = strings.TrimSpace(string(notice))
	}
	return result
}

// platformInstalled reports whether this run installed targetVersion, given
// the version file's state from before it. The version must be recorded and the
// file replaced: "different", not "newer", as a Pi has no reliable clock.
func platformInstalled(before fs.FileInfo, beforeErr error, targetVersion string) bool {
	after, err := os.Stat(platformVersionPath)
	if err != nil {
		return false
	}
	replaced := errors.Is(beforeErr, fs.ErrNotExist) ||
		beforeErr == nil && (!os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()))
	installed, err := os.ReadFile(platformVersionPath)
	return replaced && err == nil &&
		strings.TrimPrefix(strings.TrimSpace(string(installed)), "v") == strings.TrimPrefix(targetVersion, "v")
}

// updateUnitStates returns the ActiveState of the update timer and service.
func (s *Service) updateUnitStates(ctx context.Context) ([]string, error) {
	var states []string
	for _, unit := range []string{updateUnitName + ".timer", updateUnitName + ".service"} {
		callCtx, cancel := context.WithTimeout(ctx, systemCommandTimeout)
		output, err := s.command(callCtx, "systemctl", "show", "-p", "ActiveState", unit).Output()
		cancel()
		if err != nil {
			return nil, fmt.Errorf("failed to read the state of %s: %w", unit, err)
		}
		state := strings.TrimPrefix(strings.TrimSpace(string(output)), "ActiveState=")
		states = append(states, state)
		// Enough for the wait, which only asks whether everything is inactive
		if state != "inactive" && state != "failed" {
			break
		}
	}
	return states, nil
}

// checkUpdateUnit reports whether an earlier update still holds the unit name,
// and whether one is left in a failed state. If systemctl itself fails, neither
// is reported, so that it never blocks an update: systemd-run has the last word.
func (s *Service) checkUpdateUnit() (running, failed bool) {
	states, err := s.updateUnitStates(context.Background())
	if err != nil {
		log.Printf("Failed to check for a running update: %v", err)
		return false, false
	}
	for _, state := range states {
		switch state {
		case "inactive":
		case "failed":
			failed = true
		default:
			running = true
		}
	}
	return running, failed
}

// waitForUpdateUnit waits until the timer and its service are both gone.
func (s *Service) waitForUpdateUnit() bool {
	// Bounds the systemctl calls too, so a hung one cannot extend the wait.
	// The last poll, made when this has expired, gets lastPollTimeout of its
	// own so it is not cut short: the total stays within the sum of the two.
	ctx, cancel := context.WithTimeout(context.Background(), s.waitTimeout)
	defer cancel()

	deadline := s.now().Add(s.waitTimeout)
	logged := false
	for {
		last := !s.now().Before(deadline)
		pollCtx, cancelPoll := ctx, context.CancelFunc(func() {})
		if last {
			pollCtx, cancelPoll = context.WithTimeout(context.Background(), lastPollTimeout)
		}
		states, err := s.updateUnitStates(pollCtx)
		cancelPoll()
		if err != nil && !logged {
			log.Printf("While waiting for the update: %v", err)
			logged = true
		}
		if err == nil && !slices.ContainsFunc(states, func(state string) bool { return state != "inactive" }) {
			return true
		}
		if last {
			return false
		}
		s.sleep(s.pollInterval)
	}
}
