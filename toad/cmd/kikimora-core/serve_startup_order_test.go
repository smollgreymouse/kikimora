package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/control"
	"github.com/smollgreymouse/kikimora/toad/internal/endpoint"
	"github.com/smollgreymouse/kikimora/toad/internal/parking"
	"github.com/smollgreymouse/kikimora/toad/internal/platform"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
	"github.com/smollgreymouse/kikimora/toad/internal/toadctl"
)

// R8B §2.8b (2026-11-17 residual audit): runServe ordering tests prove the
// persisted desired/default policy validation happens after lifecycle replay,
// but before the initial route-authority proof; all-off startup drains the
// dormant owner's synthetic zone instead of activating it.

// startupOrderRouteManager is an in-memory writer for runServe ordering tests.
// The all-off startup proof needs a selected-route snapshot, but must never
// read the host's route table or subscribe to its netlink events.
type startupOrderRouteManager struct {
	executor *routing.Fake
}

func (*startupOrderRouteManager) ReconcileEndpointPolicy(context.Context, endpoint.Policy) error {
	return nil
}

func (*startupOrderRouteManager) RemoveEndpointPolicy(context.Context, endpoint.Policy) error {
	return nil
}

func (*startupOrderRouteManager) ApplyParking(context.Context, parking.DesiredState) error {
	return nil
}

func (m *startupOrderRouteManager) Snapshot(ctx context.Context) (routing.KernelState, error) {
	return m.executor.Snapshot(ctx)
}

func (*startupOrderRouteManager) NormalizeSelectedRoute(context.Context, routing.SelectedRouteDesired) (routing.SelectedRouteIdentity, error) {
	return routing.SelectedRouteIdentity{}, nil
}

func (*startupOrderRouteManager) PreflightSelectedRoute(context.Context, netip.Prefix, routing.SelectedRouteIdentity, *routing.SelectedRoute) error {
	return nil
}

func (*startupOrderRouteManager) ReconcileSelectedRoute(context.Context, routing.SelectedRouteDesired, *routing.SelectedRoute) (platform.SelectedReconcileResult, error) {
	return platform.SelectedReconcileResult{}, nil
}

func (*startupOrderRouteManager) RemoveSelectedRoute(context.Context, routing.SelectedRoute) error {
	return nil
}

func (*startupOrderRouteManager) NormalizeManagedPark(context.Context, netip.Prefix) (routing.SelectedParkIdentity, error) {
	return routing.SelectedParkIdentity{}, nil
}

func (*startupOrderRouteManager) PreflightManagedPark(context.Context, netip.Prefix, routing.SelectedParkIdentity, *routing.SelectedRoute) error {
	return nil
}

func (*startupOrderRouteManager) ReconcileManagedPark(context.Context, string, netip.Prefix, *routing.SelectedRoute) (platform.SelectedParkReconcileResult, error) {
	return platform.SelectedParkReconcileResult{}, nil
}

func (*startupOrderRouteManager) ObserveManagedPark(context.Context, netip.Prefix, routing.SelectedParkIdentity) (bool, error) {
	return false, nil
}

func (*startupOrderRouteManager) RemoveManagedPark(context.Context, string, netip.Prefix, routing.SelectedPark) error {
	return nil
}

func (*startupOrderRouteManager) SnapshotSelectedRoutes(context.Context) (map[netip.Prefix][]routing.SelectedKernelRow, error) {
	return map[netip.Prefix][]routing.SelectedKernelRow{}, nil
}

func (*startupOrderRouteManager) SubscribeSelectedRouteInvalidations(context.Context) (<-chan routing.SelectedRouteInvalidation, error) {
	return nil, platform.ErrSelectedRouteObserverUnsupported
}

var _ platform.RouteManager = (*startupOrderRouteManager)(nil)

// countingRouteManager wraps the in-memory writer and records the selected-
// route writer handout plus every snapshot the reconciler's proof takes.
type countingRouteManager struct {
	platform.RouteManager
	mu        sync.Mutex
	handouts  int
	snapshots int
}

func (c *countingRouteManager) Snapshot(ctx context.Context) (routing.KernelState, error) {
	c.mu.Lock()
	c.snapshots++
	c.mu.Unlock()
	return c.RouteManager.Snapshot(ctx)
}

func (c *countingRouteManager) SnapshotSelectedRoutes(ctx context.Context) (map[netip.Prefix][]routing.SelectedKernelRow, error) {
	c.mu.Lock()
	c.snapshots++
	c.mu.Unlock()
	return c.RouteManager.SnapshotSelectedRoutes(ctx)
}

func (c *countingRouteManager) counts() (handouts, snapshots int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.handouts, c.snapshots
}

// startupOrderServeOptions extends the hermetic serve options with the R8B
// §2.8 startup inputs: a state dir (desired.json), the go+go ownership gate,
// a dormant-owner bypass.conf and a no-op Leshy reload (the harness never
// restarts a system Leshy from a unit test).
func startupOrderServeOptions(t *testing.T, roles map[string]bool, bypassOwner string) (serveOptions, string) {
	t.Helper()
	opts, root := hermeticServeOptions(t)
	hermeticServeConfig(t, root)
	// A second role so a contradiction is expressible: with one role,
	// desired=false is simply the all-off.
	password := filepath.Join(root, "oc.password")
	two := fmt.Sprintf(`name = "two"
protocol = "openconnect"
interface = "kktwo"
mtu = 1380
state_dir = %q
address = ["10.0.0.2/24"]

[openconnect]
gateway = "vpn.example.test"
username = "tester"
vpn_protocol = "anyconnect"
auth_group = ""
password_file = %q
token_mode = "none"
token_secret_file = ""
user_agent = ""
server_cert = ""
disable_udp = false
disable_ipv6 = false
`, root, password)
	if err := os.WriteFile(filepath.Join(root, "configs", "two.toml"), []byte(two), 0o600); err != nil {
		t.Fatal(err)
	}

	opts.configs = []string{
		filepath.Join(root, "configs", "one.toml"),
		filepath.Join(root, "configs", "two.toml"),
	}

	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	opts.stateDir = stateDir
	desired := fmt.Sprintf(`{"schema":1,"active_profile":"default","roles":{%s}}`, desiredRolesJSON(roles))
	if err := os.WriteFile(filepath.Join(stateDir, "desired.json"), []byte(desired), 0o600); err != nil {
		t.Fatal(err)
	}
	if bypassOwner != "" {
		if err := config.WriteBypassMode(opts.bypassConfig, bypassOwner); err != nil {
			t.Fatalf("seed bypass.conf: %v", err)
		}
	}
	ownership := filepath.Join(root, "ownership.toml")
	if err := os.WriteFile(ownership, []byte("routing_owner = \"go\"\ntunnel_owner = \"go\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts.ownershipConfig = ownership
	noReload := false
	opts.leshyReload = &noReload
	return opts, root
}

func seedManagedAllOffStartup(t *testing.T, opts *serveOptions, root string) string {
	t.Helper()
	roleStateRoot := filepath.Join(root, "role-state")
	opts.roleStateDir = roleStateRoot
	for _, entry := range []struct {
		role, zone string
		priority   int
	}{
		{role: "one", zone: "one-zone", priority: 100},
		{role: "two", zone: "two-zone", priority: 101},
	} {
		roleStateDir := filepath.Join(roleStateRoot, entry.role)
		if err := os.MkdirAll(roleStateDir, 0o700); err != nil {
			t.Fatalf("create role state for %s: %v", entry.role, err)
		}
		path := filepath.Join(opts.configDir, entry.role+".toml")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		stateAt := strings.Index(string(data), "state_dir = ")
		if stateAt < 0 {
			t.Fatalf("%s has no state_dir field", path)
		}
		stateLineEnd := strings.Index(string(data[stateAt:]), "\n")
		if stateLineEnd < 0 {
			t.Fatalf("%s has no newline after state_dir field", path)
		}
		stateLineEnd += stateAt
		withRoleState := append([]byte(nil), data[:stateAt]...)
		withRoleState = append(withRoleState, []byte(fmt.Sprintf("state_dir = %q", roleStateDir))...)
		data = append(withRoleState, data[stateLineEnd:]...)
		needle := "address = ["
		at := strings.Index(string(data), needle)
		if at < 0 {
			t.Fatalf("%s has no top-level address field", path)
		}
		lineEnd := strings.Index(string(data[at:]), "\n")
		if lineEnd < 0 {
			t.Fatalf("%s has no newline after address field", path)
		}
		lineEnd += at + 1
		withPolicy := fmt.Sprintf("leshy_zone = %q\n\n[endpoint_policy]\nrule_priority = %d\n\n", entry.zone, entry.priority)
		updated := append(append([]byte(nil), data[:lineEnd]...), []byte(withPolicy)...)
		updated = append(updated, data[lineEnd:]...)
		if err := os.WriteFile(path, updated, 0o600); err != nil {
			t.Fatalf("write managed role config %s: %v", path, err)
		}
	}

	const activationID = "0123456789abcdef0123456789abcdef"
	const generation = 1
	marker := fmt.Sprintf(`{"schema":2,"socket":%q,"core_version":"test","managed_zones":["one-zone","two-zone"],"activation_id":"%s","mode_generation":%d}`,
		opts.socket, activationID, generation)
	if err := os.WriteFile(filepath.Join(opts.configDir, "leshy-managed.json"), []byte(marker), 0o600); err != nil {
		t.Fatalf("write committed managed marker: %v", err)
	}
	if err := control.WriteCommittedModeGeneration(opts.stateDir, generation); err != nil {
		t.Fatalf("write committed mode generation: %v", err)
	}
	if _, err := control.EnsurePrivilegedAuthKey(opts.stateDir, false); err != nil {
		t.Fatalf("seed privileged auth key: %v", err)
	}
	for _, role := range []string{"one", "two"} {
		dir := filepath.Join(roleStateRoot, role)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("create role state for %s: %v", role, err)
		}
		checkpoint := routing.SelectedRoutesCheckpoint{
			Schema:          routing.SelectedRoutesCheckpointSchema,
			Role:            role,
			RouteGeneration: 1,
			Entries:         []routing.SelectedRoute{},
			ActivationID:    activationID,
			ModeGeneration:  generation,
			Platform:        routing.RuntimeCheckpointPlatform(),
		}
		if err := routing.WriteSelectedRoutesCheckpoint(filepath.Join(dir, "selected-routes.json"), checkpoint); err != nil {
			t.Fatalf("write empty managed checkpoint for %s: %v", role, err)
		}
	}

	binaryPath := filepath.Join(root, "leshy-test-binary")
	if err := os.WriteFile(binaryPath, []byte("test leshy executable\n"), 0o700); err != nil {
		t.Fatalf("write temporary Leshy binary: %v", err)
	}
	return binaryPath
}

func seedMatchingAllOffStopRequestJournal(t *testing.T, opts serveOptions) (switchID, stopRequestID string) {
	t.Helper()
	const (
		switchIDValue      = "22222222222222222222222222222222"
		stopRequestIDValue = "33333333333333333333333333333333"
		activationID       = "0123456789abcdef0123456789abcdef"
	)
	journal := control.ProfileSwitchJournal{
		Schema:      control.ProfileSwitchJournalSchema,
		Phase:       control.ProfileSwitchBypassInProgress,
		ID:          switchIDValue,
		Operation:   control.ProfileSwitchOperation,
		Intent:      control.ProfileSwitchIntentDisconnectAll,
		FromProfile: "default", ToProfile: "default",
		FromDefault: "one", ToDefault: config.BypassDirect, ConfiguredDefault: "one",
		PreviousDesired: control.PersistedDesiredState{
			Schema: 1, ActiveProfile: "default", Roles: map[string]bool{"one": true, "two": true},
		},
		TargetDesired: control.PersistedDesiredState{
			Schema: 1, ActiveProfile: "default", Roles: map[string]bool{"one": false, "two": false},
		},
		StopRequest: &control.ProfileSwitchStopRequest{
			ID: stopRequestIDValue, SwitchID: switchIDValue, ActivationID: activationID,
			ModeGeneration: 1, Intent: "all_off",
		},
	}
	if err := control.WriteProfileSwitchJournal(opts.stateDir, journal); err != nil {
		t.Fatalf("seed matching pending DisconnectAll journal: %v", err)
	}
	return switchIDValue, stopRequestIDValue
}

type runServeStartupObserver struct {
	mu               sync.Mutex
	serviceReads     int
	jobReads         int
	processPID       int
	processPIDDelta  int
	invocationID     string
	peerInvocationID string
	binaryPath       string
	configPath       string
	startJobReady    chan struct{}
	activeReady      chan struct{}
	waitingForStart  chan struct{}
	permitConsumed   chan error
	waitingOnce      sync.Once
	mutateConfig     bool
	rejectedActions  []string
	scopedRecovery   bool
	recoveryStarted  bool
	recoveryStopped  bool
	recoveryStarts   int
	recoveryPermits  int
	recoveryActions  []string
}

func newRunServeStartupObserver(binaryPath, configPath string) *runServeStartupObserver {
	return &runServeStartupObserver{
		processPID:       4242,
		invocationID:     "11111111111111111111111111111111",
		peerInvocationID: "11111111111111111111111111111111",
		binaryPath:       binaryPath,
		configPath:       configPath,
		startJobReady:    make(chan struct{}),
		activeReady:      make(chan struct{}),
		waitingForStart:  make(chan struct{}),
		permitConsumed:   make(chan error, 1),
	}
}

func (o *runServeStartupObserver) ReadServiceIdentity() (control.StartupLeshyServiceIdentity, error) {
	o.mu.Lock()
	o.serviceReads++
	read := o.serviceReads
	recoveryStarted := o.recoveryStarted
	recoveryStarts := o.recoveryStarts
	recoveryPermits := o.recoveryPermits
	activeReady := o.activeReady
	scopedRecovery := o.scopedRecovery
	o.mu.Unlock()
	identity := control.StartupLeshyServiceIdentity{
		Type: "exec", ControlGroup: "/system.slice/leshy.service",
		BinaryPath: o.binaryPath, ConfigPath: o.configPath,
		ExecStartArgs: []string{o.binaryPath, o.configPath},
	}
	if scopedRecovery {
		if !recoveryStarted {
			identity.ActiveState = "inactive"
			return identity, nil
		}
		o.waitingOnce.Do(func() { close(o.waitingForStart) })
		select {
		case <-activeReady:
			if recoveryPermits >= recoveryStarts {
				identity.ActiveState = "active"
				identity.InvocationID = o.invocationID
				identity.MainPID = o.processPID
				return identity, nil
			}
		default:
		}
		<-o.startJobReady
		select {
		case <-activeReady:
			if recoveryPermits >= recoveryStarts {
				identity.ActiveState = "active"
				identity.InvocationID = o.invocationID
				identity.MainPID = o.processPID
			} else {
				identity.ActiveState = "activating"
				identity.InvocationID = o.invocationID
			}
		default:
			identity.ActiveState = "activating"
			identity.InvocationID = o.invocationID
		}
		return identity, nil
	}
	if read <= 2 {
		// Permit preparation reads the service identity once, then its final
		// pre-publish validation reads it again. The normal start job remains
		// waiting until the subsequent passive wait observes this job.
		identity.ActiveState = "inactive"
		return identity, nil
	}
	o.waitingOnce.Do(func() { close(o.waitingForStart) })
	select {
	case <-activeReady:
		identity.ActiveState = "active"
		identity.InvocationID = o.invocationID
		identity.MainPID = o.processPID
		return identity, nil
	default:
	}
	<-o.startJobReady
	select {
	case <-activeReady:
		identity.ActiveState = "active"
		identity.InvocationID = o.invocationID
		identity.MainPID = o.processPID
	default:
		identity.ActiveState = "activating"
		identity.InvocationID = o.invocationID
		identity.ControlPID = 5151
	}
	return identity, nil
}

func (o *runServeStartupObserver) ReadUnitJob() (id, jobType string, active bool, err error) {
	o.mu.Lock()
	o.jobReads++
	read := o.jobReads
	recoveryStarted := o.recoveryStarted
	recoveryStopped := o.recoveryStopped
	recoveryStarts := o.recoveryStarts
	recoveryPermits := o.recoveryPermits
	activeReady := o.activeReady
	scopedRecovery := o.scopedRecovery
	o.mu.Unlock()
	if scopedRecovery && recoveryStarted {
		// The recovery path observes the start job before it asks for the
		// service identity again. Release the test at that boundary so it
		// can make the simulated start job ready instead of deadlocking.
		o.waitingOnce.Do(func() { close(o.waitingForStart) })
		select {
		case <-activeReady:
			if recoveryPermits >= recoveryStarts {
				return "", "", false, nil
			}
		default:
		}
		<-o.startJobReady
		select {
		case <-activeReady:
			if recoveryPermits >= recoveryStarts {
				return "", "", false, nil
			}
		default:
		}
		return fmt.Sprintf("%d", 52+recoveryStarts), "start", true, nil
	}
	if scopedRecovery && recoveryStopped {
		return "", "", false, nil
	}
	if read == 1 {
		return "53", "start", false, nil
	}
	select {
	case <-o.activeReady:
		return "", "", false, nil
	default:
	}
	<-o.startJobReady
	select {
	case <-o.activeReady:
		return "", "", false, nil
	default:
		return "53", "start", true, nil
	}
}

func (o *runServeStartupObserver) ReadProcessIdentity(pid int) (control.StartupLeshyProcessIdentity, error) {
	o.mu.Lock()
	delta := o.processPIDDelta
	o.mu.Unlock()
	return control.StartupLeshyProcessIdentity{
		PID:            pid + delta,
		StartTimeTicks: 9876,
		Cgroup:         "0::/system.slice/leshy.service\n",
	}, nil
}

func (o *runServeStartupObserver) ConsumeStartupPermit(peer control.StartupLeshyPeerIdentity, authorize func(string, string) (bool, error)) error {
	if o.mutateConfig {
		if err := os.WriteFile(o.configPath, []byte("changed after permit\n"), 0o600); err != nil {
			o.permitConsumed <- err
			return err
		}
	}
	peer.PID = 5151
	peer.UID = 0
	peer.StartTimeTicks = 123
	peer.Cgroup = "0::/system.slice/leshy.service\n"
	peer.Command = []string{"/usr/libexec/leshy", "wait-leshy-startup", "--socket", "test.sock"}
	o.mu.Lock()
	peerInvocationID := o.peerInvocationID
	o.mu.Unlock()
	if peerInvocationID != "" {
		peer.InvocationID = peerInvocationID
	}
	if err := control.ValidateStartupLeshyPeerIdentity(peer); err != nil {
		o.permitConsumed <- err
		return err
	}
	ready, err := authorize(peer.InvocationID, peer.JobID)
	if err == nil && !ready {
		err = fmt.Errorf("startup permit did not authorize the simulated peer")
	}
	if err == nil && o.scopedRecovery {
		o.mu.Lock()
		o.recoveryPermits++
		if o.recoveryStarts > 1 {
			select {
			case <-o.activeReady:
			default:
				close(o.activeReady)
			}
		}
		o.mu.Unlock()
	}
	o.permitConsumed <- err
	return err
}

func (o *runServeStartupObserver) RejectServiceMutation(action string) error {
	o.mu.Lock()
	o.rejectedActions = append(o.rejectedActions, action)
	o.mu.Unlock()
	return fmt.Errorf("test boundary rejected unexpected Leshy %s", action)
}

func (o *runServeStartupObserver) StopLeshyForStartupRecovery(ctx context.Context) error {
	if err := o.recordRecoveryAction(ctx, "stop"); err != nil {
		return err
	}
	o.mu.Lock()
	if o.scopedRecovery {
		if o.recoveryStarted {
			o.activeReady = make(chan struct{})
		}
		o.recoveryStarted = false
		o.recoveryStopped = true
	}
	o.mu.Unlock()
	return nil
}

func (o *runServeStartupObserver) WaitCoreStartForStartupRecovery(ctx context.Context) error {
	return o.recordRecoveryAction(ctx, "wait-core")
}

func (o *runServeStartupObserver) StartLeshyForStartupRecovery(ctx context.Context) error {
	if err := o.recordRecoveryAction(ctx, "start"); err != nil {
		return err
	}
	o.mu.Lock()
	if o.scopedRecovery {
		if o.recoveryStarts > 0 {
			oldInvocationID := o.invocationID
			nextInvocationID := fmt.Sprintf("%032x", o.recoveryStarts+1)
			o.invocationID = nextInvocationID
			if o.peerInvocationID == oldInvocationID {
				o.peerInvocationID = nextInvocationID
			}
		}
		o.recoveryStarts++
		o.recoveryStopped = false
	}
	o.recoveryStarted = true
	o.mu.Unlock()
	return nil
}

func (o *runServeStartupObserver) recordRecoveryAction(ctx context.Context, action string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	o.mu.Lock()
	o.recoveryActions = append(o.recoveryActions, action)
	o.mu.Unlock()
	return nil
}

func installSystemctlMutationGuard(t *testing.T, root string, allowedActions ...string) string {
	t.Helper()
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(root, "systemctl-calls.log")
	shim := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$KIKIMORA_SYSTEMCTL_LOG\"\ncase \"$*\" in\n"
	for _, action := range allowedActions {
		shim += fmt.Sprintf("  %q) exit 0 ;;\n", action)
	}
	shim += "  *) exit 97 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(binDir, "systemctl"), []byte(shim), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KIKIMORA_SYSTEMCTL_LOG", logPath)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

func desiredRolesJSON(roles map[string]bool) string {
	parts := make([]string, 0, len(roles))
	for name, on := range roles {
		parts = append(parts, fmt.Sprintf("%q:%v", name, on))
	}
	return strings.Join(parts, ",")
}

// installCountingWriter swaps the runServe writer factory for the counting
// wrapper and restores it at cleanup.
func installCountingWriter(t *testing.T) *countingRouteManager {
	t.Helper()
	counter := &countingRouteManager{}
	previous := defaultRouteManager
	defaultRouteManager = func() (platform.RouteManager, routing.Executor) {
		counter.mu.Lock()
		counter.handouts++
		counter.mu.Unlock()
		t.Logf("factory: handout #%d", counter.handouts)
		executor := &routing.Fake{}
		routes := &startupOrderRouteManager{executor: executor}
		counter.RouteManager = routes
		return counter, executor
	}
	t.Cleanup(func() { defaultRouteManager = previous })
	return counter
}

type startupRoleProcess struct {
	done   chan error
	once   sync.Once
	cancel context.CancelFunc
}

func (p *startupRoleProcess) Wait() error { return <-p.done }
func (p *startupRoleProcess) Stop() error {
	p.once.Do(func() {
		if p.cancel != nil {
			p.cancel()
		}
		p.done <- nil
	})
	return nil
}

type startupToadHandler struct{ snapshot toadctl.Snapshot }

func (h startupToadHandler) Handle(_ context.Context, request toadctl.Request) toadctl.Response {
	snapshot := h.snapshot
	if request.Generation != 0 {
		snapshot.Generation = request.Generation
	}
	validation := toadctl.ValidationResult{
		Healthy: true, State: "healthy",
		Families: snapshot.Families,
	}
	return toadctl.Response{
		Version: toadctl.ProtocolVersion, ID: request.ID, OK: true,
		Snapshot: &snapshot, Validation: &validation,
	}
}

func (startupToadHandler) WaitForRevision(ctx context.Context, _ uint64) (toadctl.Snapshot, error) {
	<-ctx.Done()
	return toadctl.Snapshot{}, ctx.Err()
}

type startupUnmanagedInterfaceVerifier struct{}

func (startupUnmanagedInterfaceVerifier) EnsureUnmanaged(context.Context, string) (platform.ManagedInterfaceOwnership, error) {
	return platform.ManagedInterfaceOwnership{}, nil
}

type startupRoleLauncher struct {
	socket          string
	stateDir        string
	failRole        string
	readyRouteRoles map[string]bool
	mu              sync.Mutex
	started         []string
	snapshot        control.Snapshot
	snapshots       map[string]control.Snapshot
}

func (l *startupRoleLauncher) Start(_ context.Context, path string) (control.Process, error) {
	cfg, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	response, err := control.Call(l.socket, control.Request{Version: control.APIVersion, Method: "Snapshot"})
	if err != nil {
		return nil, fmt.Errorf("read startup admission state before starting %s: %w", cfg.Name, err)
	}
	if response.Snapshot == nil {
		return nil, fmt.Errorf("startup admission snapshot is missing before starting %s", cfg.Name)
	}
	wantRouteReady := l.readyRouteRoles[cfg.Name]
	if response.Snapshot.StartupReady || response.Snapshot.RouteAuthorityReady != wantRouteReady {
		return nil, fmt.Errorf("target role %s started with startupReady=%v routeAuthorityReady=%v, want false/%v",
			cfg.Name, response.Snapshot.StartupReady, response.Snapshot.RouteAuthorityReady, wantRouteReady)
	}
	if l.stateDir != "" {
		_, journalExists, journalErr := control.ReadProfileSwitchJournal(l.stateDir)
		if journalErr != nil {
			return nil, fmt.Errorf("read startup journal before starting %s: %w", cfg.Name, journalErr)
		}
		if journalExists == wantRouteReady {
			return nil, fmt.Errorf("target role %s started with journalExists=%v, routeAuthorityReady=%v", cfg.Name, journalExists, wantRouteReady)
		}
	}
	l.mu.Lock()
	l.started = append(l.started, cfg.Name)
	l.snapshot = *response.Snapshot
	if l.snapshots == nil {
		l.snapshots = make(map[string]control.Snapshot)
	}
	l.snapshots[cfg.Name] = *response.Snapshot
	l.mu.Unlock()
	if cfg.Name == l.failRole {
		return nil, fmt.Errorf("injected startup role failure for %s", cfg.Name)
	}
	// The core intentionally clears the previous generation before launching a
	// replacement. The first accepted Toad snapshot establishes the new one.
	const generation = uint64(1)
	socket := filepath.Join(cfg.StateDir, "control.sock")
	_ = os.Remove(socket)
	processCtx, cancel := context.WithCancel(context.Background())
	handler := startupToadHandler{snapshot: toadctl.Snapshot{
		ProtocolVersion:  toadctl.ProtocolVersion,
		Revision:         1,
		Generation:       generation,
		State:            "ready",
		InterfaceName:    cfg.Interface,
		IfIndex:          7,
		MTU:              cfg.MTU,
		Addresses:        []string{"10.0.0.2/24"},
		RouteReady:       true,
		Families:         toadctl.RouteFamilies{IPv4: toadctl.FamilyReadiness{Configured: true, Ready: true}},
		SessionConnected: true,
		Endpoint:         "198.51.100.2:443",
		Capabilities: toadctl.Capabilities{
			Validate: true, Rebind: true, RestartTransportKeepingTUN: true,
		},
		UpdatedAt: time.Now().UTC(),
	}}
	server := toadctl.Server{Socket: socket, Handler: handler}
	go func() { _ = server.Serve(processCtx) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, dialErr := net.DialTimeout("unix", socket, 20*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			return &startupRoleProcess{done: make(chan error, 1), cancel: cancel}, nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	return nil, fmt.Errorf("the test Toad control socket did not become ready")
}

func seedDirectOwnerConnectRoleStartup(t *testing.T, opts *serveOptions, root string, connectAll bool) (string, control.ProfileSwitchJournal) {
	t.Helper()
	binaryPath := seedManagedAllOffStartup(t, opts, root)
	configPath := filepath.Join(opts.configDir, "two.toml")
	configData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	updatedConfig := strings.ReplaceAll(string(configData), "vpn.example.test", "198.51.100.2")
	if err := os.WriteFile(configPath, []byte(updatedConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if connectAll {
		configPath = filepath.Join(opts.configDir, "one.toml")
		configData, err = os.ReadFile(configPath)
		if err != nil {
			t.Fatal(err)
		}
		updatedConfig = strings.ReplaceAll(string(configData), "vpn.example.test", "198.51.100.3")
		if err := os.WriteFile(configPath, []byte(updatedConfig), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.WriteProfileDefaults(opts.configDir, config.ProfileDefaults{Profiles: map[string]string{"default": "two"}}); err != nil {
		t.Fatal(err)
	}
	checkpoint := filepath.Join(opts.roleStateDir, "two", "selected-routes.json")
	if err := os.Remove(checkpoint); err != nil {
		t.Fatalf("remove the target role's missing-checkpoint fixture: %v", err)
	}
	intent := control.ProfileSwitchIntentConnectRole
	targetRoles := map[string]bool{"one": false, "two": true}
	if connectAll {
		intent = control.ProfileSwitchIntentConnectAll
		targetRoles["one"] = true
	}
	journal := control.ProfileSwitchJournal{
		Schema:      control.ProfileSwitchJournalSchema,
		Phase:       control.ProfileSwitchBypassInProgress,
		ID:          "0123456789abcdef0123456789abcdef",
		Operation:   control.ProfileSwitchOperation,
		Intent:      intent,
		FromProfile: "default", ToProfile: "default",
		FromDefault: config.BypassDirect, ToDefault: "two", ConfiguredDefault: "two",
		PreviousDesired: control.PersistedDesiredState{Schema: 1, ActiveProfile: "default", Roles: map[string]bool{"one": false, "two": false}},
		TargetDesired:   control.PersistedDesiredState{Schema: 1, ActiveProfile: "default", Roles: targetRoles},
	}
	store := control.FileDesiredStateStore{Path: filepath.Join(opts.stateDir, "desired.json")}
	if err := store.Save(context.Background(), journal.TargetDesired); err != nil {
		t.Fatal(err)
	}
	if err := control.WriteProfileSwitchJournal(opts.stateDir, journal); err != nil {
		t.Fatal(err)
	}
	return binaryPath, journal
}

func TestRunServeDirectOwnerConnectRoleStartupRecovery(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the installed systemd startup gate is Linux-only")
	}
	for _, tc := range []struct {
		name           string
		connectAll     bool
		failRole       bool
		failReload     bool
		failFinalProof bool
		wantError      string
	}{
		{name: "target starts under closed admission and completes scoped reload"},
		{name: "ConnectAll starts remaining roles after owner proof and journal removal", connectAll: true},
		{name: "role start failure preserves journal", failRole: true, wantError: "injected startup role failure"},
		{name: "scoped reload identity failure preserves journal", failReload: true, wantError: "configuration identity changed"},
		{name: "final desired proof failure preserves journal", failFinalProof: true, wantError: "durable profile defaults differ"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, root := startupOrderServeOptions(t, map[string]bool{"one": false, "two": false}, "two")
			binaryPath, journal := seedDirectOwnerConnectRoleStartup(t, &opts, root, tc.connectAll)
			opts.leshyReload = nil // exercise the scoped systemd startup path
			opts.beforeDesiredStateRestore = func(ctx context.Context, manager *control.Manager) error {
				deadline := time.Now().Add(10 * time.Second)
				var snapshot control.Snapshot
				for time.Now().Before(deadline) {
					snapshot = manager.Snapshot()
					if snapshot.Underlay.Epoch != 0 {
						return nil
					}
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(50 * time.Millisecond):
					}
				}
				return fmt.Errorf("underlay was not initialized before target restore: epoch=%d summary=%q", snapshot.Underlay.Epoch, snapshot.UnderlaySummary)
			}
			launcher := &startupRoleLauncher{socket: opts.socket, stateDir: opts.stateDir}
			if tc.connectAll {
				launcher.readyRouteRoles = map[string]bool{"one": true}
			}
			opts.managedInterfaceVerifier = startupUnmanagedInterfaceVerifier{}
			if tc.failRole {
				launcher.failRole = "two"
			}
			opts.launcher = launcher
			observer := newRunServeStartupObserver(binaryPath, opts.leshyConfig)
			observer.mutateConfig = tc.failReload
			observer.scopedRecovery = true
			opts.startupLeshyObserver = observer
			installSystemctlMutationGuard(t, root)
			installCountingWriter(t)
			var startupFailureSnapshot chan control.Snapshot
			if tc.wantError != "" {
				startupFailureSnapshot = make(chan control.Snapshot, 1)
				opts.startupFailureSnapshot = func(snapshot control.Snapshot) {
					startupFailureSnapshot <- snapshot
				}
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- runServe(ctx, opts) }()

			if tc.failRole {
				select {
				case err := <-done:
					if err == nil || !strings.Contains(err.Error(), tc.wantError) {
						t.Fatalf("startup error = %v, want %q", err, tc.wantError)
					}
				case <-time.After(30 * time.Second):
					cancel()
					<-done
					t.Fatal("role-start failure did not fail startup")
				}
			} else {
				select {
				case <-observer.waitingForStart:
				case err := <-done:
					t.Fatalf("direct-to-owner startup failed before the scoped Leshy reload: %v", err)
				case <-time.After(45 * time.Second):
					cancel()
					<-done
					t.Fatal("direct-to-owner startup did not reach the scoped Leshy reload")
				}
				response, err := control.Call(opts.socket, control.Request{Version: control.APIVersion, Method: "Snapshot"})
				if err != nil || response.Snapshot == nil {
					t.Fatalf("read startup snapshot while the journal fence is active: response=%#v err=%v", response, err)
				}
				if response.Snapshot.StartupReady || response.Snapshot.RouteAuthorityReady {
					t.Fatalf("startup admission opened before journal completion: %+v", *response.Snapshot)
				}
				close(observer.startJobReady)
				select {
				case err := <-observer.permitConsumed:
					if tc.failReload {
						if err == nil || !strings.Contains(err.Error(), tc.wantError) {
							t.Fatalf("reload permit error = %v, want %q", err, tc.wantError)
						}
					} else if err != nil {
						t.Fatalf("the scoped Leshy start did not consume its permit: %v", err)
					}
				case err := <-done:
					t.Fatalf("startup exited before its scoped Leshy permit was checked: %v", err)
				case <-time.After(20 * time.Second):
					cancel()
					<-done
					t.Fatal("the scoped Leshy start did not consume its permit")
				}
				if tc.failFinalProof {
					if err := config.WriteProfileDefaults(opts.configDir, config.ProfileDefaults{Profiles: map[string]string{"default": "one"}}); err != nil {
						t.Fatal(err)
					}
				}
				if !tc.failReload {
					close(observer.activeReady)
				}
				if tc.failReload || tc.failFinalProof {
					select {
					case err := <-done:
						if err == nil || !strings.Contains(err.Error(), tc.wantError) {
							t.Fatalf("startup error = %v, want %q", err, tc.wantError)
						}
					case <-time.After(30 * time.Second):
						cancel()
						<-done
						t.Fatal("direct-to-owner startup failure did not fail closed")
					}
				} else {
					deadline := time.Now().Add(30 * time.Second)
					for time.Now().Before(deadline) {
						select {
						case err := <-done:
							t.Fatalf("direct-to-owner startup failed: %v", err)
						default:
						}
						response, callErr := control.Call(opts.socket, control.Request{Version: control.APIVersion, Method: "Snapshot"})
						if callErr == nil && response.Snapshot != nil && response.Snapshot.StartupReady {
							if !response.Snapshot.RouteAuthorityReady {
								t.Fatalf("startup opened without route authority: %+v", *response.Snapshot)
							}
							break
						}
						time.Sleep(50 * time.Millisecond)
					}
					response, err := control.Call(opts.socket, control.Request{Version: control.APIVersion, Method: "Snapshot"})
					if err != nil || response.Snapshot == nil || !response.Snapshot.StartupReady || !response.Snapshot.RouteAuthorityReady {
						cancel()
						<-done
						t.Fatalf("startup never opened after the journaled policy proof: response=%#v err=%v", response, err)
					}
				}
			}

			launcher.mu.Lock()
			started := append([]string(nil), launcher.started...)
			launchSnapshot := launcher.snapshot
			launchSnapshots := make(map[string]control.Snapshot, len(launcher.snapshots))
			for name, snapshot := range launcher.snapshots {
				launchSnapshots[name] = snapshot
			}
			launcher.mu.Unlock()
			wantStarted := []string{"two"}
			if tc.connectAll {
				wantStarted = append(wantStarted, "one")
			}
			if len(started) != len(wantStarted) {
				t.Fatalf("startup launched roles %v, want %v", started, wantStarted)
			}
			for i := range wantStarted {
				if started[i] != wantStarted[i] {
					t.Fatalf("startup launched roles %v, want ordered starts %v", started, wantStarted)
				}
			}
			if launchSnapshots["two"].StartupReady || launchSnapshots["two"].RouteAuthorityReady {
				t.Fatalf("target role launched with startup admission open: %+v", launchSnapshot)
			}
			if tc.connectAll && (launchSnapshots["one"].StartupReady || !launchSnapshots["one"].RouteAuthorityReady) {
				t.Fatalf("remaining ConnectAll role did not start after route proof: %+v", launchSnapshots["one"])
			}

			current, exists, err := control.ReadProfileSwitchJournal(opts.stateDir)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantError != "" {
				if !exists || current.ID != journal.ID {
					t.Fatalf("failed startup lost its exact recovery journal: journal=%+v exists=%v err=%v", current, exists, err)
				}
				select {
				case snapshot := <-startupFailureSnapshot:
					if snapshot.StartupReady || snapshot.RouteAuthorityReady {
						t.Fatalf("failed startup opened route authority: %+v", snapshot)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("startup failure snapshot was not captured")
				}
			} else if exists {
				t.Fatalf("successful startup retained the completed recovery journal: %+v", current)
			}
			if tc.wantError == "" {
				cancel()
				select {
				case err := <-done:
					if err != nil && !errors.Is(err, context.Canceled) {
						t.Fatalf("serve exited with error after cancellation: %v", err)
					}
				case <-time.After(15 * time.Second):
					t.Fatal("serve did not stop after the successful startup test")
				}
			}
		})
	}
}

func TestRunServeValidatesDesiredPolicyBeforeAuthorityProof(t *testing.T) {
	// The contradiction: bypass owner "one" desired=false while the sibling
	// "two" stays desired. Startup must fail with the named validation error
	// and the route-authority proof must never run (R8B §2.8b).
	opts, _ := startupOrderServeOptions(t, map[string]bool{"one": false, "two": true}, "one")
	counter := installCountingWriter(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runServe(ctx, opts) }()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the contradictory policy must fail startup")
		}
		if !strings.Contains(err.Error(), "validate the persisted desired/default policy") {
			t.Fatalf("startup failed with the wrong error: %v", err)
		}
	case <-time.After(30 * time.Second):
		cancel()
		<-done
		t.Fatal("runServe did not fail within the deadline; the validation ran after the proof")
	}
	// Wiring is required for lifecycle replay, but it performs no route I/O.
	// The first proof observation must still wait until desired-state checks
	// have passed.
	handouts, snapshots := counter.counts()
	if handouts != 1 {
		t.Fatalf("the route writer handout count = %d, want one dependency handout before replay", handouts)
	}
	if snapshots != 0 {
		t.Fatalf("the route writer observed %d snapshots before desired-policy validation", snapshots)
	}
}

func TestRunServeAllOffStartsWithDormantOwner(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the installed systemd startup gate is Linux-only")
	}
	// R8B §2.8 permanent rows: all roles desired=false + bypass=role →
	// startup succeeds all-off with an effective-direct policy; the dormant
	// owner's synthetic zone leaves the generated config; no VPN starts. The
	// committed marker and complete empty checkpoint inventory are part of the
	// managed-mode authority proof, not test-only shortcuts.
	opts, root := startupOrderServeOptions(t, map[string]bool{"one": false, "two": false}, "one")
	binaryPath := seedManagedAllOffStartup(t, &opts, root)
	opts.leshyReload = nil
	observer := newRunServeStartupObserver(binaryPath, opts.leshyConfig)
	opts.startupLeshyObserver = observer
	systemctlLog := installSystemctlMutationGuard(t, root)
	counter := installCountingWriter(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runServe(ctx, opts) }()

	select {
	case <-observer.waitingForStart:
	case err := <-done:
		t.Fatalf("managed all-off startup failed before the normal systemd start job: %v", err)
	case <-time.After(30 * time.Second):
		cancel()
		<-done
		t.Fatal("all-off startup did not reach the passive systemd start-job wait")
	}

	snapshot := func() control.Snapshot {
		t.Helper()
		response, err := control.Call(opts.socket, control.Request{Version: control.APIVersion, Method: "Snapshot"})
		if err != nil {
			t.Fatalf("read bootstrap control snapshot: %v", err)
		}
		if response.Snapshot == nil {
			t.Fatalf("Snapshot returned no state: %#v", response)
		}
		return *response.Snapshot
	}
	if state := snapshot(); state.StartupReady {
		t.Fatal("the control socket reported readiness before the normal Leshy start job")
	}
	blocked, err := control.Call(opts.socket, control.Request{Version: control.APIVersion, Method: "DisconnectAll"})
	if err != nil {
		t.Fatalf("send mutation during bootstrap: %v", err)
	}
	if blocked.APIError == nil || blocked.APIError.Code != "startup_in_progress" {
		t.Fatalf("bootstrap mutation was not rejected by the read-only gate: %#v", blocked)
	}

	close(observer.startJobReady)
	select {
	case err := <-observer.permitConsumed:
		if err != nil {
			t.Fatalf("normal start-job peer did not consume the exact startup permit: %v", err)
		}
	case <-done:
		t.Fatal("runServe exited while the simulated Leshy start job was consuming its permit")
	case <-time.After(15 * time.Second):
		t.Fatal("the simulated Leshy peer did not reach the permit check")
	}
	if state := snapshot(); state.StartupReady {
		t.Fatal("the control socket reported readiness before active process/config proof")
	}
	close(observer.activeReady)

	deadline := time.Now().Add(30 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Fatalf("all-off startup failed: %v", err)
		default:
		}
		if state := snapshot(); state.StartupReady {
			ready = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !ready {
		cancel()
		<-done
		t.Fatal("readiness never opened after the normal start job, invocation, PID and config proofs")
	}

	zones, err := config.ReadLeshyZones(opts.leshyConfig)
	if err != nil {
		t.Fatalf("read effective-direct Leshy config: %v", err)
	}
	for _, zone := range zones {
		if zone.Name == config.BypassList {
			t.Fatalf("the dormant owner's synthetic zone survived the all-off drain: %#v", zones)
		}
	}
	// The writer is handed out after the drain (the reconciler is installed).
	if handouts, _ := counter.counts(); handouts == 0 {
		t.Fatal("the route writer was never handed out; the reconciler never started")
	}
	// The operator configuration survived the all-off startup untouched.
	mode, err := os.ReadFile(opts.bypassConfig)
	if err != nil {
		t.Fatalf("read back bypass.conf: %v", err)
	}
	if strings.TrimSpace(string(mode)) != "one" {
		t.Fatalf("bypass.conf was rewritten by the all-off startup: %q", mode)
	}
	observer.mu.Lock()
	rejectedActions := append([]string(nil), observer.rejectedActions...)
	observer.mu.Unlock()
	if len(rejectedActions) != 0 {
		t.Fatalf("startup attempted to mutate the real Leshy service: %v", rejectedActions)
	}
	if data, err := os.ReadFile(systemctlLog); err == nil && len(data) != 0 {
		t.Fatalf("startup reached the systemctl boundary despite injected observations: %s", data)
	} else if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read the systemctl guard log: %v", err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("all-off serve exited with error: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("all-off serve did not stop after context cancel")
	}
}

func TestRunServeCompletesMatchingAllOffStopRequestBeforeReady(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the installed systemd startup gate is Linux-only")
	}
	opts, root := startupOrderServeOptions(t, map[string]bool{"one": false, "two": false}, "one")
	binaryPath := seedManagedAllOffStartup(t, &opts, root)
	opts.leshyReload = nil
	for _, role := range []string{"one", "two"} {
		path := filepath.Join(opts.roleStateDir, role, "selected-routes.json")
		if err := os.Remove(path); err != nil {
			t.Fatalf("remove %s checkpoint to exercise proof-backed inventory restore: %v", role, err)
		}
	}

	switchID, stopRequestID := seedMatchingAllOffStopRequestJournal(t, opts)
	const activationID = "0123456789abcdef0123456789abcdef"

	observer := newRunServeStartupObserver(binaryPath, opts.leshyConfig)
	opts.startupLeshyObserver = observer
	installSystemctlMutationGuard(t, root)
	installCountingWriter(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runServe(ctx, opts) }()

	select {
	case <-observer.waitingForStart:
	case err := <-done:
		t.Fatalf("matching StopRequest startup failed before the normal systemd start job: %v", err)
	case <-time.After(30 * time.Second):
		cancel()
		<-done
		t.Fatal("matching StopRequest startup did not reach the passive systemd start-job wait")
	}

	// The early all-off drain must keep the original durable request intact.
	// The startup finalizer consumes it only after the normal Leshy start job and
	// the final route/process ownership proofs.
	retained, exists, err := control.ReadProfileSwitchJournal(opts.stateDir)
	if err != nil || !exists || retained.ID != switchID || retained.StopRequest == nil || retained.StopRequest.ID != stopRequestID {
		t.Fatalf("early all-off drain did not retain the exact StopRequest: exists=%t err=%v journal=%#v", exists, err, retained)
	}
	if retained.BypassHandover != nil || retained.DrainReceipt != nil {
		t.Fatalf("the no-handover StopRequest fixture was rewritten during the early drain: %#v", retained)
	}
	for _, role := range []string{"one", "two"} {
		checkpoint, err := routing.ReadSelectedRoutesCheckpoint(filepath.Join(opts.roleStateDir, role, "selected-routes.json"))
		if err != nil {
			t.Fatalf("read proof-backed all-off checkpoint for %s: %v", role, err)
		}
		if checkpoint.ActivationID != activationID || checkpoint.ModeGeneration != 1 || len(checkpoint.Entries) != 0 {
			t.Fatalf("all-off checkpoint for %s is not empty and activation-fenced: %#v", role, checkpoint)
		}
	}
	stateResponse, err := control.Call(opts.socket, control.Request{Version: control.APIVersion, Method: "Snapshot"})
	if err != nil || stateResponse.Snapshot == nil {
		t.Fatalf("read startup snapshot before the systemd start job: snapshot=%#v err=%v", stateResponse.Snapshot, err)
	}
	if stateResponse.Snapshot.StartupReady {
		t.Fatal("startup readiness opened before the normal Leshy start job")
	}
	for _, role := range stateResponse.Snapshot.Roles {
		if role.DesiredEnabled || role.State != "Stopped" {
			t.Fatalf("all-off startup launched or retained role %q: %#v", role.ID, role)
		}
	}

	close(observer.startJobReady)
	select {
	case err := <-observer.permitConsumed:
		if err != nil {
			t.Fatalf("normal start-job peer did not consume the exact startup permit: %v", err)
		}
	case <-done:
		t.Fatal("runServe exited while the simulated Leshy start job was consuming its permit")
	case <-time.After(15 * time.Second):
		t.Fatal("the simulated Leshy peer did not reach the permit check")
	}
	close(observer.activeReady)

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Fatalf("matching StopRequest startup failed: %v", err)
		default:
		}
		stateResponse, err = control.Call(opts.socket, control.Request{Version: control.APIVersion, Method: "Snapshot"})
		if err == nil && stateResponse.Snapshot != nil && stateResponse.Snapshot.StartupReady {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if stateResponse.Snapshot == nil || !stateResponse.Snapshot.StartupReady {
		cancel()
		<-done
		t.Fatal("readiness never opened after the all-off proof and original StopRequest finalization")
	}
	if _, exists, err := control.ReadProfileSwitchJournal(opts.stateDir); err != nil || exists {
		t.Fatalf("startup finalizer did not consume the original StopRequest journal: exists=%t err=%v", exists, err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("runServe exited with error after context cancel: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("runServe did not stop after context cancel")
	}
}

func TestRunServeResumesMatchingAllOffStopRequestAfterProofFailure(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the installed systemd startup gate is Linux-only")
	}
	opts, root := startupOrderServeOptions(t, map[string]bool{"one": false, "two": false}, "one")
	binaryPath := seedManagedAllOffStartup(t, &opts, root)
	opts.leshyReload = nil
	for _, role := range []string{"one", "two"} {
		if err := os.Remove(filepath.Join(opts.roleStateDir, role, "selected-routes.json")); err != nil {
			t.Fatalf("remove %s checkpoint to exercise proof-backed inventory restore: %v", role, err)
		}
	}
	switchID, stopRequestID := seedMatchingAllOffStopRequestJournal(t, opts)
	installSystemctlMutationGuard(t, root)
	installCountingWriter(t)

	// The first process persists empty, activation-fenced checkpoints, then
	// fails closed on a foreign systemd invocation. A fresh runServe must replay
	// the original durable request using those checkpoints.
	firstObserver := newRunServeStartupObserver(binaryPath, opts.leshyConfig)
	firstObserver.peerInvocationID = "44444444444444444444444444444444"
	opts.startupLeshyObserver = firstObserver
	firstCtx, cancelFirst := context.WithCancel(context.Background())
	firstDone := make(chan error, 1)
	go func() { firstDone <- runServe(firstCtx, opts) }()
	select {
	case <-firstObserver.waitingForStart:
	case err := <-firstDone:
		t.Fatalf("first startup failed before recording all-off checkpoints: %v", err)
	case <-time.After(30 * time.Second):
		cancelFirst()
		<-firstDone
		t.Fatal("first startup did not reach the simulated Leshy start-job wait")
	}
	close(firstObserver.startJobReady)
	select {
	case err := <-firstObserver.permitConsumed:
		if err == nil {
			t.Fatal("the foreign Leshy invocation unexpectedly consumed the startup permit")
		}
	case <-firstDone:
		t.Fatal("first startup exited before checking the Leshy invocation")
	case <-time.After(15 * time.Second):
		t.Fatal("first startup did not reject the foreign Leshy invocation")
	}
	select {
	case err := <-firstDone:
		if err == nil {
			t.Fatal("first startup accepted the foreign Leshy invocation")
		}
	case <-time.After(15 * time.Second):
		cancelFirst()
		<-firstDone
		t.Fatal("first startup did not fail closed after the invocation proof failed")
	}
	cancelFirst()

	retained, exists, err := control.ReadProfileSwitchJournal(opts.stateDir)
	if err != nil || !exists || retained.ID != switchID || retained.StopRequest == nil || retained.StopRequest.ID != stopRequestID {
		t.Fatalf("failed startup did not retain the exact durable StopRequest: exists=%t err=%v journal=%#v", exists, err, retained)
	}
	if retained.BypassHandover != nil || retained.DrainReceipt != nil {
		t.Fatalf("failed startup manufactured route-handover evidence: %#v", retained)
	}
	for _, role := range []string{"one", "two"} {
		checkpoint, err := routing.ReadSelectedRoutesCheckpoint(filepath.Join(opts.roleStateDir, role, "selected-routes.json"))
		if err != nil {
			t.Fatalf("read all-off checkpoint left by failed startup for %s: %v", role, err)
		}
		if checkpoint.ActivationID != "0123456789abcdef0123456789abcdef" || checkpoint.ModeGeneration != 1 || len(checkpoint.Entries) != 0 {
			t.Fatalf("failed startup left a nonempty or unfenced checkpoint for %s: %#v", role, checkpoint)
		}
	}

	// Replay the same durable state with a valid systemd invocation. The
	// StopRequest can be consumed only after all-off resource verification.
	secondObserver := newRunServeStartupObserver(binaryPath, opts.leshyConfig)
	opts.startupLeshyObserver = secondObserver
	secondCtx, cancelSecond := context.WithCancel(context.Background())
	defer cancelSecond()
	secondDone := make(chan error, 1)
	go func() { secondDone <- runServe(secondCtx, opts) }()
	select {
	case <-secondObserver.waitingForStart:
	case err := <-secondDone:
		t.Fatalf("restart failed before the valid Leshy start job: %v", err)
	case <-time.After(30 * time.Second):
		cancelSecond()
		<-secondDone
		t.Fatal("restart did not reach the simulated Leshy start-job wait")
	}
	close(secondObserver.startJobReady)
	select {
	case err := <-secondObserver.permitConsumed:
		if err != nil {
			t.Fatalf("restart did not consume the valid startup permit: %v", err)
		}
	case <-secondDone:
		t.Fatal("restart exited while validating the Leshy invocation")
	case <-time.After(15 * time.Second):
		t.Fatal("restart did not reach the startup permit check")
	}
	close(secondObserver.activeReady)

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-secondDone:
			t.Fatalf("restart failed while restoring the exact StopRequest: %v", err)
		default:
		}
		response, callErr := control.Call(opts.socket, control.Request{Version: control.APIVersion, Method: "Snapshot"})
		if callErr == nil && response.Snapshot != nil && response.Snapshot.StartupReady {
			if _, exists, readErr := control.ReadProfileSwitchJournal(opts.stateDir); readErr != nil || exists {
				t.Fatalf("restart opened Ready without durably completing the original journal: exists=%t err=%v", exists, readErr)
			}
			cancelSecond()
			select {
			case err := <-secondDone:
				if err != nil && !errors.Is(err, context.Canceled) {
					t.Fatalf("restart exited with error after context cancel: %v", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("restarted runServe did not stop after context cancel")
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancelSecond()
	<-secondDone
	t.Fatal("restart never opened readiness after replaying the all-off proof")
}

func TestRunServeAllOffRejectsInvalidStartupProof(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the installed systemd startup gate is Linux-only")
	}
	for _, tc := range []struct {
		name             string
		peerInvocationID string
		processPIDDelta  int
		mutateConfig     bool
		wantConsumedErr  bool
	}{
		{name: "foreign invocation", peerInvocationID: "22222222222222222222222222222222", wantConsumedErr: true},
		{name: "changed config bytes", mutateConfig: true, wantConsumedErr: true},
		{name: "wrong main pid", processPIDDelta: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, root := startupOrderServeOptions(t, map[string]bool{"one": false, "two": false}, "one")
			binaryPath := seedManagedAllOffStartup(t, &opts, root)
			opts.leshyReload = nil
			observer := newRunServeStartupObserver(binaryPath, opts.leshyConfig)
			observer.peerInvocationID = tc.peerInvocationID
			observer.processPIDDelta = tc.processPIDDelta
			observer.mutateConfig = tc.mutateConfig
			opts.startupLeshyObserver = observer
			systemctlLog := installSystemctlMutationGuard(t, root)
			installCountingWriter(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- runServe(ctx, opts) }()

			select {
			case <-observer.waitingForStart:
			case err := <-done:
				t.Fatalf("startup failed before the simulated normal start job: %v", err)
			case <-time.After(30 * time.Second):
				cancel()
				<-done
				t.Fatal("startup did not reach the passive systemd start-job wait")
			}
			close(observer.startJobReady)
			select {
			case err := <-observer.permitConsumed:
				if tc.wantConsumedErr && err == nil {
					t.Fatal("invalid peer/config facts consumed the startup permit")
				}
				if !tc.wantConsumedErr && err != nil {
					t.Fatalf("valid peer did not consume the startup permit: %v", err)
				}
			case <-done:
				t.Fatal("runServe exited before the startup peer checked its permit")
			case <-time.After(15 * time.Second):
				t.Fatal("startup peer did not reach the permit check")
			}
			if !tc.wantConsumedErr {
				close(observer.activeReady)
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("startup accepted an invalid post-permit process/config identity")
				}
			case <-time.After(20 * time.Second):
				cancel()
				<-done
				t.Fatal("invalid startup proof did not fail closed")
			}
			if data, err := os.ReadFile(systemctlLog); err == nil && len(data) != 0 {
				t.Fatalf("startup reached the systemctl boundary: %s", data)
			} else if err != nil && !os.IsNotExist(err) {
				t.Fatalf("read the systemctl guard log: %v", err)
			}
		})
	}
}
