//go:build e2e

// Package e2e is the end-to-end test of go-up (DESIGN §5): it installs real Go releases into
// /usr/local/go of a Debian container, from a server that stands in for go.dev and dl.google.com
// (mockgodev) on a network with no way out. The two names lead to that server and a certificate
// authority made for the run is trusted in the container, so go-up runs unchanged. It is built
// only with the e2e tag and needs docker; DESIGN §5 says how to run it.
package e2e

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	goroot = "/usr/local/go"

	// brokenVersion is a release, newer than newRelease, whose file is oldRelease's: the go it
	// installs does not report it, so go-up has to roll back.
	brokenVersion = "go1.27.99"

	// label marks every container, network and image of the test. Its value is when the run
	// started, in seconds since the epoch.
	label = "go-up-e2e"
	// staleAfter is how long ago a run must have started for what it left to be removed: longer
	// than any run takes, so that a run going on at the same time is left alone.
	staleAfter = time.Hour
)

// runLabel is the label of what this run creates.
var runLabel = label + "=" + strconv.FormatInt(time.Now().Unix(), 10)

// listing is a release that go.dev lists, with the file it serves for it.
type listing struct {
	version string
	file    archive
	// stall stops the transfer of the file in the middle.
	stall bool
}

var (
	// current is what go.dev lists: newRelease is the latest.
	current = []listing{{version: newRelease.version, file: newRelease}, {version: oldRelease.version, file: oldRelease}}
	// broken lists brokenVersion as the latest.
	broken = append([]listing{{version: brokenVersion, file: oldRelease}}, current...)
)

// treeState is what GOROOT must hold after a step.
type treeState int

const (
	// unchanged: GOROOT is, byte for byte, what it was before the step.
	unchanged treeState = iota
	// absent: there is no GOROOT.
	absent
	// holdsNew: GOROOT holds the files of newRelease, with their modes, all owned by root, and
	// its go reports newRelease.
	holdsNew
)

// step is one run of go-up in the client container.
type step struct {
	name string
	// feed, when not nil, replaces what go.dev lists from this step on.
	feed []listing
	// user runs go-up, with a temporary directory of its own; root when empty.
	user string
	// sudo runs go-up as root through sudo, from user, keeping the user's HOME, as sudo -E and
	// macOS's sudo do.
	sudo     bool
	args     []string
	wantExit int
	// want are members of the JSON document that go-up writes on stdout.
	want map[string]any
	tree treeState
}

func TestE2E(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatal("the end-to-end test needs docker:", err)
	}
	removeStale(t)
	archives := fetchArchives(t)
	newContents := contents(t, filepath.Join(archives, newRelease.filename))
	oldContents := contents(t, filepath.Join(archives, oldRelease.filename))
	image := buildImage(t)
	files := buildFiles(t)

	tests := []struct {
		name string
		// installed is the release in GOROOT before the first step, if any.
		installed *archive
		feed      []listing
		steps     []step
	}{
		{
			name:      "upgrade and rollback as root",
			installed: &oldRelease,
			feed:      current,
			steps: []step{
				{name: "check exit code", args: []string{"check", "--exit-code"}, wantExit: 2},
				{name: "check", args: []string{"check", "--json"}, want: map[string]any{
					"installed": true, "current_version": oldRelease.version, "target_version": newRelease.version,
					"action": "upgrade", "update_available": true, "detected_mode": "archive",
					"goroot": goroot, "go_binary": goroot + "/bin/go",
					"artifact": map[string]any{
						"filename": newRelease.filename, "sha256": newRelease.sha256,
						"url": "https://go.dev/dl/" + newRelease.filename,
					},
				}},
				{name: "upgrade", args: []string{"--yes", "--json"}, tree: holdsNew, want: map[string]any{
					"status": "updated", "previous_version": oldRelease.version, "installed_version": newRelease.version,
					"mode": "archive", "goroot": goroot, "path_verified": true, "path_shadowed": false,
				}},
				// The go of brokenVersion reports oldRelease: the tree of newRelease is put back.
				{name: "rollback", feed: broken, args: []string{"--yes", "--json"}, wantExit: 1, want: map[string]any{
					"status": "error", "code": "verification_failed",
				}},
			},
		},
		{
			name:      "upgrade through sudo",
			installed: &oldRelease,
			feed:      current,
			steps: []step{
				// Without a terminal sudo cannot ask for the password.
				{name: "sudo needs a password", user: "guest", args: []string{"--yes", "--json"}, wantExit: 1, want: map[string]any{
					"status": "error", "code": "elevation_required",
				}},
				{name: "no elevation", user: "gopher", args: []string{"--yes", "--json", "--no-elevate"}, wantExit: 1, want: map[string]any{
					"status": "error", "code": "elevation_required",
				}},
				{name: "upgrade", user: "gopher", args: []string{"--yes", "--json"}, tree: holdsNew, want: map[string]any{
					"status": "updated", "previous_version": oldRelease.version, "installed_version": newRelease.version,
					"mode": "archive", "goroot": goroot, "path_verified": true,
				}},
				{name: "up to date", user: "gopher", args: []string{"--yes", "--json"}, want: map[string]any{
					"status": "up_to_date", "previous_version": newRelease.version, "installed_version": newRelease.version,
				}},
			},
		},
		{
			// Every go that go-up runs as root gets nothing of the user's: no file of root's lands
			// in the user's home, which every step checks.
			name:      "root through sudo keeping HOME",
			installed: &oldRelease,
			feed:      current,
			steps: []step{
				{name: "check", user: "gopher", sudo: true, args: []string{"check", "--json"}, want: map[string]any{
					"current_version": oldRelease.version, "action": "upgrade",
				}},
				{name: "upgrade", user: "gopher", sudo: true, args: []string{"--yes", "--json"}, tree: holdsNew, want: map[string]any{
					"status": "updated", "previous_version": oldRelease.version, "installed_version": newRelease.version,
				}},
			},
		},
		{
			name: "fresh install",
			feed: current,
			steps: []step{
				{name: "check exit code", args: []string{"check", "--exit-code"}, wantExit: 2, tree: absent},
				{name: "check", args: []string{"check", "--json"}, tree: absent, want: map[string]any{
					"installed": false, "current_version": "", "target_version": newRelease.version,
					"action": "install", "update_available": true, "detected_mode": "not_installed", "goroot": goroot,
					"artifact": map[string]any{"filename": newRelease.filename, "sha256": newRelease.sha256},
				}},
				{name: "install", args: []string{"--yes", "--json"}, tree: holdsNew, want: map[string]any{
					"status": "installed", "previous_version": "", "installed_version": newRelease.version,
					"mode": "archive", "goroot": goroot, "path_verified": true,
				}},
				{name: "check exit code after", args: []string{"check", "--exit-code"}},
				{name: "check after", args: []string{"check", "--json"}, want: map[string]any{
					"installed": true, "current_version": newRelease.version, "action": "none",
					"update_available": false, "artifact": nil,
				}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := start(t, image, files, archives)
			e.serve(t, tt.feed)
			if tt.installed != nil {
				e.installOld(t, *tt.installed)
			}
			for _, s := range tt.steps {
				if !t.Run(s.name, func(t *testing.T) { e.step(t, s, newContents) }) {
					return
				}
			}
		})
	}

	t.Run("interrupted", func(t *testing.T) {
		e := start(t, image, files, archives)
		e.installOld(t, oldRelease)
		e.sh(t, "cp -a "+goroot+" /opt/go-old")

		if !t.Run("stalled download", func(t *testing.T) {
			e.serve(t, []listing{{version: newRelease.version, file: newRelease, stall: true}})
			before := e.snapshot(t)
			run := e.background(t)
			e.waitLog(t, "stalled ")
			if !e.terminate(t) {
				t.Fatal("go-up ended before the signal")
			}
			res := run.wait(t)
			check(t, res, 1, map[string]any{"status": "error", "code": "interrupted"})
			if after := e.snapshot(t); after != before {
				t.Error("GOROOT changed")
			}
			e.noLeftovers(t)
		}) {
			return
		}

		// Signals at points across a complete run, which takes full: whatever the step, GOROOT
		// holds one complete release afterwards, and a new run completes the upgrade. A signal
		// that arrives once Go is installed and verified changes nothing: go-up reports what it
		// did, with exit status 0.
		e.serve(t, current)
		began := time.Now()
		check(t, e.goUp(t, "", false, "--yes", "--json"), 0, map[string]any{"status": "updated"})
		full := time.Since(began)
		t.Logf("a complete upgrade takes %v", full.Round(time.Millisecond))

		for _, f := range []float64{0.1, 0.3, 0.5, 0.7, 0.8, 0.9, 0.95, 0.98} {
			t.Run(fmt.Sprintf("signal at %.0f%%", f*100), func(t *testing.T) {
				e.sh(t, "rm -rf "+goroot+" && cp -a /opt/go-old "+goroot)
				run := e.background(t)
				time.Sleep(time.Duration(f * float64(full)))
				delivered := e.terminate(t)
				res := run.wait(t)

				doc := decode(t, res)
				switch {
				case res.exit == 0 && doc["status"] == "updated":
				case res.exit == 1 && doc["code"] == "interrupted":
				default:
					t.Fatalf("exit status %d, document %v; want 0 and updated or 1 and interrupted\nstderr:\n%s", res.exit, doc, res.stderr)
				}
				e.noLeftovers(t)
				holds, next := oldRelease.version, map[string]any{"status": "updated"}
				switch got := e.contents(t, goroot); got {
				case oldContents:
					if res.exit == 0 {
						t.Fatalf("go-up reported %v, but GOROOT holds %s", doc["status"], oldRelease.version)
					}
				case newContents:
					holds, next = newRelease.version, map[string]any{"status": "up_to_date"}
				default:
					t.Fatalf("GOROOT holds neither release:\n%s", firstDifference(got, newContents))
				}
				t.Logf("signal delivered: %v; exit status %d, status %v, code %v; GOROOT holds %s",
					delivered, res.exit, doc["status"], doc["code"], holds)

				check(t, e.goUp(t, "", false, "--yes", "--json"), 0, next)
				if got := e.contents(t, goroot); got != newContents {
					t.Fatalf("GOROOT does not hold %s:\n%s", newRelease.version, firstDifference(got, newContents))
				}
				e.noLeftovers(t)
			})
		}
	})
}

// env is a client container, where go-up runs, and the mockgodev container that it reaches as
// go.dev and dl.google.com, on a network of their own with no way out.
type env struct {
	client, mock string
	// config is the configuration file of mockgodev, on this side.
	config string
}

// start starts the containers of an env from image, with the directory files, which holds
// go-up, mockgodev and the certificates of the run, in /e2e, and the release files of the
// directory archives in /archives. They are removed when the test ends.
func start(t *testing.T, image, files, archives string) *env {
	name := "go-up-e2e-" + strings.ToLower(rand.Text()[:10])
	e := &env{client: name + "-client", mock: name + "-mock", config: filepath.Join(t.TempDir(), "config.json")}
	if err := os.WriteFile(e.config, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	docker(t, "network", "create", "--internal", "--label", runLabel, name)
	t.Cleanup(func() { docker(t, "network", "rm", name) })
	t.Cleanup(func() {
		if t.Failed() {
			logs, _ := exec.Command("docker", "logs", e.mock).CombinedOutput()
			t.Logf("mockgodev:\n%s", logs)
		}
		docker(t, "rm", "--force", e.client, e.mock)
	})
	mounts := []string{"--volume", files + ":/e2e:ro", "--volume", archives + ":/archives:ro"}
	docker(t, append(append([]string{"run", "--detach", "--name", e.mock, "--label", runLabel, "--platform", "linux/amd64",
		"--network", name, "--network-alias", "go.dev", "--network-alias", "dl.google.com",
		"--volume", filepath.Dir(e.config) + ":/srv:ro"}, mounts...),
		image, "/e2e/mockgodev", "-config", "/srv/config.json", "-cert", "/e2e/cert.pem", "-key", "/e2e/key.pem")...)
	docker(t, append(append([]string{"run", "--detach", "--name", e.client, "--label", runLabel, "--platform", "linux/amd64",
		"--network", name}, mounts...), image, "sleep", "infinity")...)

	// go-up owned by root, as a package installs it, and the authority of the run trusted.
	e.sh(t, "install -m 0755 /e2e/go-up /usr/local/bin/go-up && cp /e2e/ca.crt /usr/local/share/ca-certificates/go-up-e2e.crt && update-ca-certificates >/dev/null")
	// bash, not sh, has /dev/tcp.
	if res := runDocker(t, exec.Command("docker", "exec", e.client, "bash", "-c",
		"for i in $(seq 100); do (exec 3<>/dev/tcp/go.dev/443) 2>/dev/null && exit 0; sleep 0.1; done; exit 1")); res.exit != 0 {
		t.Fatal("mockgodev does not answer")
	}
	// What go-up reaches is mockgodev, and nothing else.
	if out, err := exec.Command("docker", "exec", e.client, "timeout", "5", "bash", "-c", "exec 3<>/dev/tcp/1.1.1.1/443").CombinedOutput(); err == nil {
		t.Fatalf("the client container reaches the internet: %s", out)
	}
	return e
}

// installOld puts the release a in GOROOT, as an administrator who unpacks it does.
func (e *env) installOld(t *testing.T, a archive) {
	e.sh(t, "tar --no-same-owner --no-same-permissions -C /usr/local -xzf /archives/"+a.filename)
}

// serve makes go.dev list feed, newest first.
func (e *env) serve(t *testing.T, feed []listing) {
	type file struct {
		Path  string `json:"path"`
		Stall bool   `json:"stall"`
	}
	releases := []map[string]any{}
	files := map[string]file{}
	for _, l := range feed {
		name := l.version + ".linux-amd64.tar.gz"
		releases = append(releases, map[string]any{
			"version": l.version, "stable": true,
			"files": []map[string]any{{
				"filename": name, "os": "linux", "arch": "amd64", "version": l.version,
				"sha256": l.file.sha256, "size": l.file.size, "kind": "archive",
			}},
		})
		files[name] = file{Path: "/archives/" + l.file.filename, Stall: l.stall}
	}
	data, err := json.Marshal(map[string]any{"feed": releases, "files": files})
	if err != nil {
		t.Fatal(err)
	}
	// mockgodev reads it at every request: it must never see half of it.
	tmp := e.config + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, e.config); err != nil {
		t.Fatal(err)
	}
}

// step runs s and checks its outcome.
func (e *env) step(t *testing.T, s step, newContents string) {
	if s.feed != nil {
		e.serve(t, s.feed)
	}
	var before string
	if s.tree == unchanged {
		before = e.snapshot(t)
	}
	check(t, e.goUp(t, s.user, s.sudo, s.args...), s.wantExit, s.want)

	switch s.tree {
	case unchanged:
		if after := e.snapshot(t); after != before {
			t.Errorf("GOROOT changed:\n%s", firstDifference(after, before))
		}
	case absent:
		if got := e.snapshot(t); got != "" {
			t.Errorf("GOROOT exists:\n%.500s", got)
		}
	case holdsNew:
		if got := e.contents(t, goroot); got != newContents {
			t.Errorf("GOROOT does not hold %s:\n%s", newRelease.version, firstDifference(got, newContents))
		}
		if owners := e.sh(t, "find "+goroot+" ! -user root -o ! -group root"); owners != "" {
			t.Errorf("files not owned by root:\n%.500s", owners)
		}
		if got, want := e.sh(t, goroot+"/bin/go version"), "go version "+newRelease.version+" linux/amd64\n"; got != want {
			t.Errorf("go version = %q, want %q", got, want)
		}
	}
	e.noLeftovers(t)
	if foreign := e.sh(t, `for h in /home/*; do find "$h" ! -user "${h##*/}"; done`); foreign != "" {
		t.Errorf("files in a home that its user does not own:\n%.1000s", foreign)
	}
}

// result is the outcome of a run of go-up.
type result struct {
	stdout, stderr string
	exit           int
}

// goUp runs go-up with args as user, with TMPDIR in the user's home, or as root when user is
// empty. With sudo, user runs it through sudo, keeping HOME.
func (e *env) goUp(t *testing.T, user string, sudo bool, args ...string) result {
	cmdArgs := []string{"exec"}
	if user != "" {
		cmdArgs = append(cmdArgs, "--user", user, "--env", "TMPDIR=/home/"+user+"/tmp")
	}
	cmdArgs = append(cmdArgs, e.client)
	if sudo {
		cmdArgs = append(cmdArgs, "sudo", "--non-interactive", "--preserve-env=HOME")
	}
	cmdArgs = append(cmdArgs, "go-up")
	return runDocker(t, exec.Command("docker", append(cmdArgs, args...)...))
}

// check fails the test when res did not end with wantExit or its document lacks want.
func check(t *testing.T, res result, wantExit int, want map[string]any) {
	t.Helper()
	if res.exit != wantExit {
		t.Fatalf("exit status %d, want %d\nstdout:\n%s\nstderr:\n%s", res.exit, wantExit, res.stdout, res.stderr)
	}
	if want == nil {
		return
	}
	if err := contains(decode(t, res), want); err != nil {
		t.Fatalf("%v\nstdout:\n%s\nstderr:\n%s", err, res.stdout, res.stderr)
	}
}

// decode returns the JSON document that res wrote on stdout, which must hold nothing else.
func decode(t *testing.T, res result) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(res.stdout), &doc); err != nil {
		t.Fatalf("stdout is not one JSON document: %v\nstdout:\n%s\nstderr:\n%s", err, res.stdout, res.stderr)
	}
	return doc
}

// contains reports which member of want got lacks or holds with another value.
func contains(got, want map[string]any) error {
	for name, w := range want {
		g, ok := got[name]
		if !ok {
			return fmt.Errorf("the document has no %q", name)
		}
		if w, ok := w.(map[string]any); ok {
			g, ok := g.(map[string]any)
			if !ok {
				return fmt.Errorf("%q is %v, want an object", name, g)
			}
			if err := contains(g, w); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			continue
		}
		if g != w {
			return fmt.Errorf("%q is %v, want %v", name, g, w)
		}
	}
	return nil
}

// running is a docker command running in the background.
type running struct {
	cmd            *exec.Cmd
	stdout, stderr bytes.Buffer
}

// pidFile is where the shell that starts go-up in the background writes its process ID, which
// go-up keeps.
const pidFile = "/tmp/e2e-go-up.pid"

// background starts go-up --yes --json as root in the background.
func (e *env) background(t *testing.T) *running {
	return startCommand(t, exec.Command("docker", "exec", e.client, "sh", "-c", `echo $$ >`+pidFile+` && exec go-up --yes --json`))
}

// startCommand starts cmd, a docker command, in the background.
func startCommand(t *testing.T, cmd *exec.Cmd) *running {
	t.Helper()
	r := &running{cmd: cmd}
	r.cmd.Stdout, r.cmd.Stderr = &r.stdout, &r.stderr
	if err := r.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return r
}

// wait waits for the command to end and returns its outcome.
func (r *running) wait(t *testing.T) result {
	t.Helper()
	err := r.cmd.Wait()
	res := result{stdout: r.stdout.String(), stderr: r.stderr.String()}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		res.exit = exit.ExitCode()
	case err != nil:
		t.Fatal(err)
	}
	return res
}

// terminate sends SIGTERM to the go-up that start started, and reports whether it was still
// running.
func (e *env) terminate(t *testing.T) bool {
	for range 50 {
		err := exec.Command("docker", "exec", e.client, "test", "-s", pidFile).Run()
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	err := exec.Command("docker", "exec", e.client, "sh", "-c", `kill -TERM "$(cat `+pidFile+`)" 2>/dev/null`).Run()
	e.sh(t, "rm -f "+pidFile)
	return err == nil
}

// waitLog waits until mockgodev logs text.
func (e *env) waitLog(t *testing.T, text string) {
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		logs, err := exec.Command("docker", "logs", e.mock).CombinedOutput()
		if err != nil {
			t.Fatalf("docker logs: %v\n%s", err, logs)
		}
		if strings.Contains(string(logs), text) {
			return
		}
	}
	t.Fatalf("mockgodev did not log %q", text)
}

// contents returns what the tree at dir holds, in the form of contents for an archive: its
// directories, and anything else but files, by type, mode and path, then the mode of each
// file, then the SHA-256 of each file. It is empty when there is no dir.
func (e *env) contents(t *testing.T, dir string) string {
	return e.sh(t, `cd `+dir+` 2>/dev/null || exit 0
find . -mindepth 1 ! -type f -printf '%y %m %p\n' | LC_ALL=C sort
find . -type f -printf '%m %p\n' | LC_ALL=C sort
find . -type f -print0 | LC_ALL=C sort -z | xargs -0 -r sha256sum`)
}

// snapshot returns a description of GOROOT that a change of any of its bytes, modes, owners,
// sizes or modification times alters, or "" when there is no GOROOT.
func (e *env) snapshot(t *testing.T) string {
	return e.sh(t, `cd `+goroot+` 2>/dev/null || exit 0
find . -printf '%y %m %u:%g %s %T@ %p %l\n' | LC_ALL=C sort
find . -type f -print0 | LC_ALL=C sort -z | xargs -0 -r sha256sum`)
}

// noLeftovers fails the test when a staging directory or a backup is next to GOROOT, or a
// temporary directory of go-up is in /tmp, where root's are, or in a user's.
func (e *env) noLeftovers(t *testing.T) {
	t.Helper()
	if left := e.sh(t, "ls -d /usr/local/.go-up-* /tmp/go-up-* /home/*/tmp/go-up-* 2>/dev/null || true"); left != "" {
		t.Errorf("left behind:\n%s", left)
	}
}

// sh runs script with sh as root in the client container and returns its stdout. The test
// fails when it fails.
func (e *env) sh(t *testing.T, script string) string {
	t.Helper()
	res := runDocker(t, exec.Command("docker", "exec", e.client, "sh", "-c", script))
	if res.exit != 0 {
		t.Fatalf("%s: exit status %d\n%s", script, res.exit, res.stderr)
	}
	return res.stdout
}

// runDocker runs cmd, a docker command, and returns its outcome.
func runDocker(t *testing.T, cmd *exec.Cmd) result {
	t.Helper()
	return startCommand(t, cmd).wait(t)
}

// docker runs docker with args and returns its stdout. The test fails when it fails.
func docker(t *testing.T, args ...string) string {
	t.Helper()
	res := runDocker(t, exec.Command("docker", args...))
	if res.exit != 0 {
		t.Fatalf("docker %s: exit status %d\n%s", strings.Join(args, " "), res.exit, res.stderr)
	}
	return res.stdout
}

// removeStale removes the containers, networks and images that a run which started more than
// staleAfter ago left behind: one that go test stopped (-timeout) before it could.
func removeStale(t *testing.T) {
	cutoff := time.Now().Add(-staleAfter).Unix()
	// stale returns the IDs of the lines "<ID> <start of the run>" of a run that started before
	// cutoff.
	stale := func(lines string) []string {
		var ids []string
		for line := range strings.Lines(lines) {
			id, started, _ := strings.Cut(strings.TrimSpace(line), " ")
			if n, err := strconv.ParseInt(started, 10, 64); err == nil && n < cutoff && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		return ids
	}
	filter, format := "label="+label, `{{.ID}} {{.Label "`+label+`"}}`
	if ids := stale(docker(t, "container", "ls", "--all", "--filter", filter, "--format", format)); len(ids) > 0 {
		t.Logf("removing the containers of an earlier run: %s", strings.Join(ids, " "))
		docker(t, append([]string{"container", "rm", "--force"}, ids...)...)
	}
	if ids := stale(docker(t, "network", "ls", "--filter", filter, "--format", format)); len(ids) > 0 {
		t.Logf("removing the networks of an earlier run: %s", strings.Join(ids, " "))
		docker(t, append([]string{"network", "rm"}, ids...)...)
	}
	if images := strings.Fields(docker(t, "image", "ls", "--quiet", "--filter", filter)); len(images) > 0 {
		inspect := append([]string{"image", "inspect", "--format", `{{.Id}} {{index .Config.Labels "` + label + `"}}`}, images...)
		if ids := stale(docker(t, inspect...)); len(ids) > 0 {
			t.Logf("removing the images of an earlier run: %s", strings.Join(ids, " "))
			docker(t, append([]string{"image", "rm", "--force"}, ids...)...)
		}
	}
}

// firstDifference shows where got first differs from want, line by line.
func firstDifference(got, want string) string {
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := range max(len(g), len(w)) {
		var gl, wl string
		if i < len(g) {
			gl = g[i]
		}
		if i < len(w) {
			wl = w[i]
		}
		if gl != wl {
			return fmt.Sprintf("line %d: got %q, want %q", i+1, gl, wl)
		}
	}
	return "no difference"
}

// buildImage builds the image of the containers from the Dockerfile, for linux/amd64. The image
// is removed when the test ends.
func buildImage(t *testing.T) string {
	dockerfile, err := os.Open("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dockerfile.Close() }()
	image := "go-up-e2e:" + strings.ToLower(rand.Text()[:10])
	// "-" reads the Dockerfile from stdin, with no context: the image needs no file.
	cmd := exec.Command("docker", "build", "--quiet", "--platform", "linux/amd64", "--label", runLabel, "--tag", image, "-")
	cmd.Stdin = dockerfile
	if res := runDocker(t, cmd); res.exit != 0 {
		t.Fatalf("docker build: exit status %d\n%s", res.exit, res.stderr)
	}
	t.Cleanup(func() { docker(t, "image", "rm", image) })
	return image
}

// buildFiles returns a directory with what the containers get from the run: go-up built for
// linux/amd64 as a release is, mockgodev, and the certificates.
func buildFiles(t *testing.T) string {
	dir := t.TempDir()
	for _, b := range []struct {
		out  string
		args []string
	}{
		{out: "go-up", args: []string{"-trimpath", "."}},
		{out: "mockgodev", args: []string{"-tags", "e2e", "./e2e/mockgodev"}},
	} {
		// go test runs in the directory of the package and puts its go first in PATH.
		cmd := exec.Command("go", append([]string{"build", "-o", filepath.Join(dir, b.out)}, b.args...)...)
		cmd.Dir = ".."
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build %s: %v\n%s", b.out, err, out)
		}
	}
	writeCertificates(t, dir)
	return dir
}

// writeCertificates writes into dir a certificate authority, ca.crt, and the certificate of
// go.dev and dl.google.com that it signs, cert.pem, with its key, key.pem. They are valid for a
// day.
func writeCertificates(t *testing.T, dir string) {
	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "go-up end-to-end test CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "go.dev"},
		DNSNames:     []string{"go.dev", "dl.google.com"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range []struct {
		name string
		typ  string
		der  []byte
	}{
		{name: "ca.crt", typ: "CERTIFICATE", der: caDER},
		{name: "cert.pem", typ: "CERTIFICATE", der: leafDER},
		{name: "key.pem", typ: "PRIVATE KEY", der: keyDER},
	} {
		data := pem.EncodeToMemory(&pem.Block{Type: f.typ, Bytes: f.der})
		if err := os.WriteFile(filepath.Join(dir, f.name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
