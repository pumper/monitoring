package acceptance

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/pumper/monitoring/internal/esl"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// TestA5Independence is the static independence check: nothing in this
// repository imports, references or connects to the Hosted PBX repository or
// its services (API, realtime, billing, bulk-call, config-generator, its
// NATS, Redis, PostgreSQL or CDR pipeline). The only PBX touch point is the
// read-only ESL connection of the agent (allowlisted commands) and passive
// packet capture by heplify.
func TestA5Independence(t *testing.T) {
	root := repoRoot(t)

	// 1. Go dependency graph: only this module, the standard library and the
	//    pinned third-party modules in go.mod; no PBX module, no replace into it.
	gomod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`(?i)hostedpbx|hosted-pbx|pbx-billing`).Match(gomod) {
		t.Fatalf("go.mod references the PBX project:\n%s", gomod)
	}
	if strings.Contains(string(gomod), "replace ") {
		t.Fatal("go.mod has replace directives (could point at the PBX tree)")
	}
	cmd := exec.Command("go", "list", "-deps", "-test", "-f", "{{if not .Standard}}{{.ImportPath}} {{.Dir}}{{end}}", "./...")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	pbxDir := os.Getenv("PBX_REPO_DIR")
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if strings.Contains(strings.ToLower(f[0]), "hostedpbx") {
			t.Errorf("imports PBX package %s", f[0])
		}
		if pbxDir != "" && len(f) > 1 && strings.HasPrefix(f[1], pbxDir) {
			t.Errorf("package %s is built from the PBX tree %s", f[0], f[1])
		}
	}

	// 2. No file in this repository points at PBX services, networks, volumes or databases.
	forbidden := regexp.MustCompile(`(?i)` + strings.Join([]string{
		`hosted-pbx-saas`, `\.\./hostedpbx`, `pumper/hostedpbx`,
		`pbx[_-]db\b`, `pbx[_-]redis`, `pbx[_-]nats`, `pbx[_-]api\b`, `pbx[_-]realtime`, `config-generator`, `bulk-call`,
		`pbx[_-]billing`, `cdr-created`, `pbx_freeswitch_config`, `CONFIG_GENERATOR_TOKEN`, `REALTIME_`, `API_TEST_DATABASE_URL`,
		`redis://`, `:6379\b`, `external:\s*true`,
	}, "|"))
	// Documents may name these to explain what is NOT used; code and deployment files may not.
	allowed := map[string]bool{"docs": true, "Monitoring.MD": true, ".pbx-baseline": true}
	skipDir := map[string]bool{".git": true, "bin": true, "dist": true, "vendor": true, "testdata": true, "fixtures": true}
	self := filepath.Join(root, "tests", "acceptance", "a5_test.go")
	// The read-only checker is the one file that must know where the PBX tree is.
	checker := filepath.Join(root, "scripts", "check-pbx-untouched.sh")
	scanned := 0
	err = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		first := strings.Split(rel, string(filepath.Separator))[0]
		if info.IsDir() {
			if skipDir[info.Name()] || allowed[first] || info.Name() == "secrets" {
				return filepath.SkipDir
			}
			return nil
		}
		if allowed[first] || p == self || p == checker || info.Size() > 2<<20 || strings.HasSuffix(p, ".md") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		scanned++
		for i, line := range strings.Split(string(b), "\n") {
			if m := forbidden.FindString(line); m != "" {
				t.Errorf("%s:%d references a PBX service or resource (%q): %s", rel, i+1, m, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 3. The agent can only send read-only FreeSWITCH commands.
	for _, c := range []string{"reloadxml", "reload mod_sofia", "sofia profile external restart", "originate user/1000 &park",
		"uuid_kill x", "fsctl shutdown", "bgapi status", "sofia status; reloadxml", "sofia xmlstatus gateway a b", "show channels"} {
		if esl.CheckAllowed(c) == nil {
			t.Errorf("allowlist accepts %q", c)
		}
	}
	for _, c := range []string{"status", "show channels count", "sofia xmlstatus", "sofia xmlstatus gateway gw1"} {
		if err := esl.CheckAllowed(c); err != nil {
			t.Errorf("allowlist refuses read-only %q: %v", c, err)
		}
	}
	t.Logf("A5 static: dependency graph clean, %d files scanned, ESL allowlist read-only", scanned)

	// 4. The PBX repository is unchanged since the baseline.
	if os.Getenv("PBX_REPO_DIR") == "" {
		t.Log("A5: PBX_REPO_DIR not set; check-pbx-untouched.sh skipped (CI has no PBX checkout)")
		return
	}
	c := exec.Command(filepath.Join(root, "scripts", "check-pbx-untouched.sh"), "check")
	c.Env = os.Environ()
	o, err := c.CombinedOutput()
	t.Logf("check-pbx-untouched.sh: %s", strings.TrimSpace(string(o)))
	if err != nil {
		t.Fatalf("PBX repository changed: %v", err)
	}
}
