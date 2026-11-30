package cluster

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"
)

// renderedFor builds a real generated config, so the refusals below are matched
// against the encoder's actual output rather than a hand-written approximation
// of it. A hand-written fixture would keep passing after an upstream change
// moved the very fields those regexps look for.
func renderedFor(t *testing.T, mutate func(*ConfigInput)) []byte {
	t.Helper()

	in := testInput()
	if mutate != nil {
		mutate(&in)
	}

	return mustGenerate(t, in).ControlPlane
}

// THE POINT OF THE VERB'S REFUSALS. Talos accepts a config naming a different
// install disk or EPHEMERAL cap and does NOTHING about it — the partitions are
// already written. Applying it would leave the state dir describing a layout the
// disk does not have, and the first sign is a PVC that never binds.
func TestReconfigureRefusesInstallTimeChanges(t *testing.T) {
	current := renderedFor(t, nil)

	for _, tc := range []struct {
		name   string
		mutate func(*ConfigInput)
		want   string
	}{
		{
			"the install disk, by serial",
			func(in *ConfigInput) { in.SystemDisk = DiskRef{Serial: "some-other-disk"} },
			"the install disk",
		},
		{
			// The realistic hardware case: a manifest switched from naming the
			// target by serial to naming it by WWID. Same disk, possibly — but
			// nothing here can prove that, and guessing wrong reinstalls.
			"the install disk, swapped to a wwid",
			func(in *ConfigInput) { in.SystemDisk = DiskRef{WWID: "naa.5000c5001b82df21"} },
			"the install disk",
		},
		{
			"the EPHEMERAL cap being introduced",
			func(in *ConfigInput) { in.DataDiskSerial = ""; in.EphemeralMaxSize = "120GB" },
			"the EPHEMERAL cap",
		},
		{
			"the data disk",
			func(in *ConfigInput) { in.DataDiskSerial = "another-data-disk" },
			"the user volume's disk",
		},
		{
			"the user volume being removed",
			func(in *ConfigInput) { in.DataDiskSerial = "" },
			"the user volume's disk",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := reconfigureRefusals(current, renderedFor(t, tc.mutate))
			if err == nil {
				t.Fatalf("reconfigure accepted a change to %s\n"+
					"  reason: it is decided when the disk is partitioned, and Talos silently "+
					"ignores a config that says otherwise", tc.want)
			}

			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the refusal does not name what changed (%q): %v", tc.want, err)
			}

			// The remedy is the whole message: there is no way to apply this
			// to a running machine, so the refusal has to say what is.
			if !strings.Contains(err.Error(), "wipe the machine") {
				t.Errorf("the refusal does not give the remedy: %v", err)
			}
		})
	}
}

// The changes this verb EXISTS for must pass. A refusal list that also refuses
// the reason anyone runs the verb is a refusal list nobody can use.
func TestReconfigureAllowsChangesARunningNodeCanTake(t *testing.T) {
	current := renderedFor(t, nil)

	for _, tc := range []struct {
		name   string
		mutate func(*ConfigInput)
	}{
		{
			// The case that motivated the whole thing: an adopted node needed
			// a registry mirror and the only way to get one was a disk wipe.
			"adding a registry mirror",
			func(in *ConfigInput) {
				in.Registries = []RegistryMirror{{Host: "reg.lan:5000", Endpoint: "http://reg.lan:5000"}}
			},
		},
		{
			"changing an existing mirror's endpoint",
			func(in *ConfigInput) {
				in.Registries = []RegistryMirror{{Host: "reg.lan:5000", Endpoint: "https://reg.lan:5000", InsecureSkipVerify: true}}
			},
		},
		{
			"nothing at all",
			nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := reconfigureRefusals(current, renderedFor(t, tc.mutate)); err != nil {
				t.Errorf("reconfigure refused a change a running node can take: %v", err)
			}
		})
	}
}

// A machine that was never brought up has no node to reconfigure, and
// generating its FIRST config here would leave a state dir claiming a machine
// exists that was never installed or bootstrapped.
func TestReconfigureRefusesAMachineThatWasNeverBroughtUp(t *testing.T) {
	err := reconfigureRunAgainst(t, t.TempDir())
	if err == nil {
		t.Fatal("reconfigure ran against a machine with no talosconfig")
	}

	if !strings.Contains(err.Error(), "never been brought up") {
		t.Errorf("the refusal does not say the machine was never brought up: %v", err)
	}

	for _, want := range []string{"tinq up", "tinq adopt"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not point at %q: %v", want, err)
		}
	}
}

// The secrets bundle is what keeps a regenerated config trusted by a node that
// is already running. Without it there is nothing to do but mint a new PKI,
// which is the one outcome this path exists to prevent — so a state dir missing
// it is a refusal, never a fresh generation.
func TestReconfigureRefusesWithoutTheSecretsBundle(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "talosconfig"), []byte("context: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := reconfigureRunAgainst(t, dir)
	if err == nil {
		t.Fatal("reconfigure ran against a state dir with no secrets bundle")
	}

	if !strings.Contains(err.Error(), "secrets bundle") {
		t.Errorf("the refusal does not name the missing secrets bundle: %v", err)
	}
}

// reconfigureRunAgainst runs Reconfigure against a state dir, with an endpoint
// nothing listens on. Every test using it asserts a refusal that must land
// BEFORE the node is dialled, so a bound of a few seconds against a wait
// measured in minutes is itself the assertion.
func reconfigureRunAgainst(t *testing.T, dir string) error {
	t.Helper()

	return runBounded(t, 10*time.Second, func() error {
		_, err := Reconfigure(context.Background(), ReconfigureOptions{
			ClusterName: "probe",
			StateDir:    dir,
			// Nothing is listening here and nothing needs to be.
			TalosEndpoint: "127.0.0.1:1",
			KubeEndpoint:  "https://127.0.0.1:6443",
			APIAddress:    "127.0.0.1",
			SystemDisk:    DiskRef{Serial: "talos-system"},
		})

		return err
	})
}

// A HOST FIREWALL RULE, as a machine's own config patch: the change that made
// the trial matter. A rule that leaves out the operator cuts off the one API
// that could take the rule back.
const firewallRulePatch = `apiVersion: v1alpha1
kind: NetworkRuleConfig
name: ingress-nodeport
portSelector:
  ports:
    - 30080
  protocol: tcp
ingress:
  - subnet: 192.168.9.2/32
`

func reconfigureOpts(dir string) ReconfigureOptions {
	return ReconfigureOptions{
		ClusterName:    "probe",
		StateDir:       dir,
		TalosEndpoint:  "127.0.0.1:1",
		KubeEndpoint:   "https://127.0.0.1:6443",
		APIAddress:     "127.0.0.1",
		ConsoleArg:     "console=ttyS0",
		SystemDisk:     DiskRef{Serial: "talos-system"},
		DataDiskSerial: "talos-data",
	}
}

// installedMachine is the state dir of a machine that was brought up from
// reconfigureOpts: its talosconfig, its secrets bundle and the config it runs.
func installedMachine(t *testing.T) (string, []byte) {
	t.Helper()

	dir := t.TempDir()

	in, err := reconfigureInput(reconfigureOpts(dir), "v1.13.7", nil)
	if err != nil {
		t.Fatal(err)
	}

	g := mustGenerate(t, in)

	for name, b := range map[string][]byte{
		"talosconfig": g.Talosconfig, "secrets.yaml": g.Secrets, "controlplane.yaml": g.ControlPlane,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return dir, g.ControlPlane
}

// recordedNode is a node that records what it was asked, in order. A step named
// in failAt returns an error instead of succeeding.
type recordedNode struct {
	calls   []string
	failAt  string
	timeout time.Duration
	applied map[string][]byte
}

func (r *recordedNode) node() reconfigureNode {
	step := func(name string, config []byte) error {
		r.calls = append(r.calls, name)

		if r.applied == nil {
			r.applied = map[string][]byte{}
		}

		r.applied[name] = config

		if r.failAt == name {
			return errors.New(name + " failed")
		}

		return nil
	}

	return reconfigureNode{
		version:  func(context.Context) (string, error) { return "v1.13.7", step("version", nil) },
		validate: func(_ context.Context, config []byte) error { return step("validate", config) },
		try: func(_ context.Context, config []byte, timeout time.Duration) error {
			r.timeout = timeout

			return step("try", config)
		},
		answers: func(context.Context) error { return step("answers", nil) },
		keep:    func(_ context.Context, config []byte) error { return step("keep", config) },
	}
}

func storedConfig(t *testing.T, dir string) []byte {
	t.Helper()

	b, err := os.ReadFile(filepath.Join(dir, "controlplane.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	return b
}

// THE ORDER IS THE SAFETY PROPERTY. The config goes to the node on trial, the
// node must then answer a NEW connection, and only then is it kept and the
// state dir rewritten. Applied for good in one call, as this verb did, a
// firewall rule that leaves out the operator is permanent: the API that could
// remove it is the one it closed, and the way back is a reinstall.
func TestReconfigureTriesAnswersThenKeeps(t *testing.T) {
	dir, was := installedMachine(t)

	opts := reconfigureOpts(dir)
	opts.ConfigPatches = []string{firewallRulePatch}

	rec := &recordedNode{}

	result, err := reconfigure(t.Context(), opts, rec.node())
	if err != nil {
		t.Fatalf("reconfigure: %s", redactErr(err))
	}

	if want := []string{"version", "validate", "try", "answers", "keep"}; !slices.Equal(rec.calls, want) {
		t.Fatalf("the node was asked %v, want %v", rec.calls, want)
	}

	if rec.timeout != ReconfigureTryTimeout || ReconfigureAnswerTimeout >= ReconfigureTryTimeout {
		t.Errorf("the trial lasts %s and the node gets %s to answer; the answer must fit inside the trial %s",
			rec.timeout, ReconfigureAnswerTimeout, ReconfigureTryTimeout)
	}

	if !result.Applied || len(result.Changes) != 1 || result.Changes[0].String() != "added NetworkRuleConfig/ingress-nodeport" {
		t.Errorf("result = applied %v, changes %v; want one added NetworkRuleConfig/ingress-nodeport", result.Applied, result.Changes)
	}

	now := storedConfig(t, dir)
	if bytes.Equal(now, was) || !strings.Contains(string(now), "name: ingress-nodeport") {
		t.Error("the state dir does not hold the config the node now runs")
	}

	// One config, three times: what was checked is what was tried and kept.
	if !bytes.Equal(rec.applied["validate"], now) || !bytes.Equal(rec.applied["try"], now) || !bytes.Equal(rec.applied["keep"], now) {
		t.Error("the node was shown different configs at validate, try and keep")
	}

	// And a second run finds nothing to do, asking the node only its version.
	again := &recordedNode{}
	if _, err := reconfigure(t.Context(), opts, again.node()); !errors.Is(err, ErrNothingToApply) {
		t.Errorf("a second run did not report nothing to apply: %v", err)
	}

	if !slices.Equal(again.calls, []string{"version"}) {
		t.Errorf("a run with nothing to apply asked the node %v", again.calls)
	}
}

// The node that stops answering under the new config keeps the OLD one: the
// config is never kept, the state dir still describes what the node runs, and
// the error says the node restores itself.
func TestReconfigureKeepsNothingWhenTheNodeStopsAnswering(t *testing.T) {
	for _, failAt := range []string{"validate", "try", "answers", "keep"} {
		t.Run(failAt, func(t *testing.T) {
			dir, was := installedMachine(t)

			opts := reconfigureOpts(dir)
			opts.ConfigPatches = []string{firewallRulePatch}

			rec := &recordedNode{failAt: failAt}

			result, err := reconfigure(t.Context(), opts, rec.node())
			if err == nil || result != nil {
				t.Fatalf("reconfigure reported success though %s failed", failAt)
			}

			if rec.calls[len(rec.calls)-1] != failAt {
				t.Errorf("the node was asked %v after %s failed", rec.calls, failAt)
			}

			if !bytes.Equal(storedConfig(t, dir), was) {
				t.Error("the state dir was rewritten with a config the node does not keep")
			}

			if failAt == "answers" {
				for _, want := range []string{"NOT kept", "restores the previous one by itself", "added NetworkRuleConfig/ingress-nodeport"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("the error does not say %q: %v", want, err)
					}
				}
			}
		})
	}
}

// A machine that is stopped is told apart from every other failure: the caller
// of a dry run goes on to start it, and compares the next time.
func TestReconfigureNamesANodeThatDoesNotAnswer(t *testing.T) {
	dir, was := installedMachine(t)

	opts := reconfigureOpts(dir)
	opts.ConfigPatches = []string{firewallRulePatch}

	rec := &recordedNode{failAt: "version"}

	if _, err := reconfigure(t.Context(), opts, rec.node()); !errors.Is(err, ErrNodeUnreachable) {
		t.Fatalf("a node that does not answer its version is not reported as unreachable: %v", err)
	}

	if !slices.Equal(rec.calls, []string{"version"}) || !bytes.Equal(storedConfig(t, dir), was) {
		t.Errorf("an unreachable node was asked %v, or the state dir changed", rec.calls)
	}

	// Every later failure is NOT that one: the node answered, and refused.
	rec = &recordedNode{failAt: "validate"}
	if _, err := reconfigure(t.Context(), opts, rec.node()); err == nil || errors.Is(err, ErrNodeUnreachable) {
		t.Errorf("a node that refused the config was reported as unreachable: %v", err)
	}
}

// A dry run is how a caller asks a person BEFORE the change: the node checks
// the config, the documents that differ are named, and nothing is applied.
func TestReconfigureDryRunNamesTheChangesAndAppliesNothing(t *testing.T) {
	dir, was := installedMachine(t)

	opts := reconfigureOpts(dir)
	opts.ConfigPatches = []string{firewallRulePatch}
	opts.Registries = []RegistryMirror{{Host: "reg.lan:5000", Endpoint: "http://reg.lan:5000"}}
	opts.DryRun = true

	rec := &recordedNode{}

	result, err := reconfigure(t.Context(), opts, rec.node())
	if err != nil {
		t.Fatalf("reconfigure: %s", redactErr(err))
	}

	if !slices.Equal(rec.calls, []string{"version", "validate"}) {
		t.Errorf("a dry run asked the node %v, want only its version and its check", rec.calls)
	}

	if result.Applied || !bytes.Equal(storedConfig(t, dir), was) {
		t.Error("a dry run applied or wrote something")
	}

	var lines []string
	for _, c := range result.Changes {
		lines = append(lines, c.String())
	}

	if !slices.Contains(lines, "added NetworkRuleConfig/ingress-nodeport") {
		t.Errorf("the changes do not name the added rule: %v", lines)
	}

	mirror := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "changed v1alpha1 ") })
	if mirror < 0 || !strings.Contains(lines[mirror], "machine.registries") {
		t.Errorf("the changes do not name the registry mirror's key path in the v1alpha1 document: %v", lines)
	}
}

// A CHANGE IS NAMED BY ITS KEY, NEVER SHOWN. The v1alpha1 document holds the
// cluster's certificate authorities and tokens; the node's own dry-run answer
// is a text diff of the whole config, which is why it is discarded. Two
// configs that differ in every secret must be reportable without one.
func TestDocumentChangesNameKeysAndNeverAValue(t *testing.T) {
	first := renderedFor(t, nil)
	second := renderedFor(t, func(in *ConfigInput) { in.ConfigPatches = []string{firewallRulePatch} })

	changes := documentChanges(first, second)
	if len(changes) < 2 {
		t.Fatalf("two configs with different secrets and one more document differ in %v", changes)
	}

	said := joinChanges(changes)

	for _, want := range []string{"changed v1alpha1 ", "cluster.token", "machine.token", "added NetworkRuleConfig/ingress-nodeport"} {
		if !strings.Contains(said, want) {
			t.Errorf("the changes do not name %q: %s", want, said)
		}
	}

	for _, config := range [][]byte{first, second} {
		var doc struct {
			Machine struct {
				Token string `yaml:"token"`
			} `yaml:"machine"`
			Cluster struct {
				Token string `yaml:"token"`
			} `yaml:"cluster"`
		}

		v1alpha1, _ := documentsByID(config)
		b, err := yaml.Marshal(v1alpha1["v1alpha1"])
		if err != nil {
			t.Fatal(err)
		}

		if err := yaml.Unmarshal(b, &doc); err != nil || doc.Machine.Token == "" || doc.Cluster.Token == "" {
			t.Fatalf("the fixture config has no tokens to leak: %v", err)
		}

		for _, secret := range []string{doc.Machine.Token, doc.Cluster.Token} {
			if strings.Contains(said, secret) {
				t.Fatal("a change line carries a secret value")
			}
		}
	}

	if strings.Contains(said, "BEGIN") {
		t.Fatal("a change line carries certificate material")
	}

	// Removed, and a document that only one side holds.
	back := documentChanges(second, first)
	if !slices.ContainsFunc(back, func(c DocumentChange) bool {
		return c.String() == "removed NetworkRuleConfig/ingress-nodeport"
	}) {
		t.Errorf("a removed document is not named: %v", back)
	}
}
