// Package main implements the kikimora-core command line interface.
//
// The command surface mirrors the legacy Bash Kikimora VPN-lifecycle verbs
// (start/stop/restart/status/interfaces/profiles) and adds the per-role Toad
// commands. Leshy/DNS/domain/route/installer commands remain owned by the
// legacy Bash runtime and are intentionally not implemented here.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/control"
	"github.com/smollgreymouse/kikimora/toad/internal/diagnostics"
	"github.com/smollgreymouse/kikimora/toad/internal/endpoint"
	"github.com/smollgreymouse/kikimora/toad/internal/leshy"
	"github.com/smollgreymouse/kikimora/toad/internal/lockfile"
	"github.com/smollgreymouse/kikimora/toad/internal/platform"
)

type configPaths []string

func (p *configPaths) String() string         { return fmt.Sprint([]string(*p)) }
func (p *configPaths) Set(value string) error { *p = append(*p, value); return nil }

// configsFromDir returns the sorted absolute paths of every *.toml in dir.
// callers that require a present directory keep the returned error; the
// Windows service treats an unreadable directory as zero managed Toads.
func configsFromDir(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() && filepath.Ext(entry.Name()) == ".toml" {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	paths := make([]string, 0, len(names))
	for _, name := range names {
		paths = append(paths, filepath.Join(dir, name))
	}
	return paths, nil
}

var coreVersion = "v0.1.0-dev"

func main() {
	if maybeRunService() {
		return
	}
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:])
	case "service":
		err = serviceCommand(os.Args[2:])
	case "status":
		err = status(os.Args[2:])
	case "wait-startup":
		err = waitStartup(os.Args[2:])
	case "wait-leshy-startup":
		err = waitLeshyStartup(os.Args[2:])
	case "wait-startup-barrier":
		err = waitStartupBarrier(os.Args[2:])
	case "watch":
		err = watch(os.Args[2:])
	case "start", "connect-all":
		err = aggregateCommand("ConnectAll", os.Args[2:])
	case "stop", "disconnect-all":
		err = aggregateCommand("DisconnectAll", os.Args[2:])
	case "connect":
		err = roleCommand("ConnectRole", os.Args[2:])
	case "disconnect":
		err = roleCommand("DisconnectRole", os.Args[2:])
	case "retry":
		err = roleCommand("RetryRole", os.Args[2:])
	case "restart":
		err = restart(os.Args[2:])
	case "interfaces":
		err = interfaces(os.Args[2:])
	case "profiles":
		err = profiles(os.Args[2:])
	case "generate-leshy":
		err = generateLeshy(os.Args[2:])
	case "leshy-mode":
		err = leshyModeCommand(os.Args[2:])
	case "diagnostics":
		err = diagnosticsCmd(os.Args[2:])
	case "recover-interrupted-role-update":
		err = recoverInterruptedRoleUpdate(os.Args[2:])
	case "version":
		err = version(os.Args[2:])
	case "help":
		err = help(os.Args[2:])
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "kikimora-core:", err)
		os.Exit(1)
	}
}

// recoverInterruptedRoleUpdate records an explicit offline DisconnectAll
// request. Holding core.lock proves no manager can race the durable recovery
// transaction; the next normal service start restores the undo image and runs
// the same all-off cleanup path as an in-session DisconnectAll.
func recoverInterruptedRoleUpdate(args []string) error {
	fs := flag.NewFlagSet("recover-interrupted-role-update", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "persistent core state directory")
	configDir := fs.String("config-dir", "", "directory containing per-Toad TOML configs")
	secretsDir := fs.String("secrets-dir", control.DefaultSecretsDirPath(), "core-owned role secret directory")
	bypassConfig := fs.String("bypass-config", config.DefaultBypassPath(), "configured default-route file")
	confirm := fs.Bool("confirm-disconnect-all", false, "confirm that the next core start may disconnect every role")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !*confirm {
		return fmt.Errorf("recovery requires --confirm-disconnect-all because it changes desired state to all-off")
	}
	if *stateDir == "" || *configDir == "" {
		return fmt.Errorf("recovery requires --state-dir and --config-dir")
	}
	coreLock, err := lockfile.Acquire(filepath.Join(*stateDir, "core.lock"))
	if err != nil {
		return fmt.Errorf("the core must be stopped before offline role-update recovery: %w", err)
	}
	defer coreLock.Close()
	requestID, err := control.QueueInterruptedRoleUpdateDisconnectAll(
		*stateDir, *configDir, *secretsDir, *bypassConfig,
	)
	if err != nil {
		return err
	}
	fmt.Printf("queued all-off recovery request %s; start kikimora-core.service to run the normal DisconnectAll proof\n", requestID)
	return nil
}

// leshyModeCommand is the privileged schema2 activation surface (Production
// Plan D4). The bearer token is read from the credential file, never from a
// command-line literal, and the enable path asks the installed Leshy for its
// own capabilities before anything is mutated.
func leshyModeCommand(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kikimora-core leshy-mode <status|enable|disable> [flags]")
	}
	switch args[0] {
	case "status":
		fs := flag.NewFlagSet("leshy-mode status", flag.ContinueOnError)
		socket := fs.String("socket", control.DefaultAddress, "local control endpoint")
		authFile := fs.String("auth-file", "", "privileged credential file")
		asJSON := fs.Bool("json", false, "machine-readable output")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		status, err := managedModeCall(*socket, "GetManagedLeshyMode", *authFile, nil, "")
		if err != nil {
			return err
		}
		return printManagedMode(status, *asJSON)
	case "enable":
		fs := flag.NewFlagSet("leshy-mode enable", flag.ContinueOnError)
		leshyPath := fs.String("leshy", "", "path to the installed leshy binary")
		socket := fs.String("socket", control.DefaultAddress, "local control endpoint")
		controlSocket := fs.String("control-socket", config.LeshyManagedDefaultSocket(), "kikimora_socket written into the managed config")
		authFile := fs.String("auth-file", "", "privileged credential file")
		asJSON := fs.Bool("json", false, "machine-readable output")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *leshyPath == "" {
			return fmt.Errorf("leshy-mode enable requires --leshy <path>")
		}
		capabilities, err := leshyCapabilities(*leshyPath)
		if err != nil {
			return err
		}
		if err := control.ValidateManagedLeshyCapabilities(capabilities); err != nil {
			return err
		}
		status, err := managedModeCall(*socket, "EnableManagedLeshy", *authFile, capabilities, "", *controlSocket)
		if err != nil {
			return err
		}
		return printManagedMode(status, *asJSON)
	case "disable":
		fs := flag.NewFlagSet("leshy-mode disable", flag.ContinueOnError)
		socket := fs.String("socket", control.DefaultAddress, "local control endpoint")
		authFile := fs.String("auth-file", "", "privileged credential file")
		asJSON := fs.Bool("json", false, "machine-readable output")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		status, err := managedModeCall(*socket, "DisableManagedLeshy", *authFile, nil, "")
		if err != nil {
			return err
		}
		return printManagedMode(status, *asJSON)
	default:
		return fmt.Errorf("unknown leshy-mode command %q", args[0])
	}
}

// managedModeCall performs one privileged mode request. The credential is read
// from the file, trimmed and sent on the wire only.
func managedModeCall(socket, method, authFile string, capabilities []string, managedSocket string, controlSocket ...string) (control.ManagedLeshyModeStatus, error) {
	token, err := readPrivilegedToken(authFile)
	if err != nil {
		return control.ManagedLeshyModeStatus{}, err
	}
	request := control.Request{
		Version:        control.APIVersion,
		Method:         method,
		PrivilegedAuth: token,
		Capabilities:   capabilities,
		AuthFile:       authFile,
	}
	if len(controlSocket) > 0 {
		request.Socket = controlSocket[0]
	}
	response, err := control.Call(socket, request)
	if err != nil {
		return control.ManagedLeshyModeStatus{}, err
	}
	if !response.OK {
		if response.Error == "" {
			response.Error = "the core refused the mode request"
		}
		return control.ManagedLeshyModeStatus{}, fmt.Errorf("%s", response.Error)
	}
	if response.ManagedMode == nil {
		return control.ManagedLeshyModeStatus{}, fmt.Errorf("the core returned no managed-mode status")
	}
	status := *response.ManagedMode
	status.Socket = managedSocketOr(status.Socket, managedSocket)
	return status, nil
}

func managedSocketOr(committed, requested string) string {
	if committed != "" {
		return committed
	}
	return requested
}

func readPrivilegedToken(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read the privileged credential: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("the privileged credential file %s is empty", path)
	}
	return token, nil
}

// leshyCapabilities runs `leshy capabilities --json` and returns the list.
func leshyCapabilities(path string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, path, "capabilities", "--json").Output()
	if err != nil {
		return nil, fmt.Errorf("run %s capabilities --json: %w", path, err)
	}
	var capabilities []string
	if err := json.Unmarshal(output, &capabilities); err != nil {
		return nil, fmt.Errorf("parse %s capabilities --json: %w", path, err)
	}
	return capabilities, nil
}

func printManagedMode(status control.ManagedLeshyModeStatus, asJSON bool) error {
	if asJSON {
		data, err := json.MarshalIndent(status, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(data))
		return nil
	}
	fmt.Printf("mode: %s\ngeneration: %d\n", status.Mode, status.Generation)
	if status.Socket != "" {
		fmt.Printf("socket: %s\n", status.Socket)
	}
	if status.ActivationIDFingerprint != "" {
		fmt.Printf("activation fingerprint: %s\n", status.ActivationIDFingerprint)
	}
	if status.Transition != "" && status.Transition != "none" {
		fmt.Printf("transition: %s\n", status.Transition)
	}
	return nil
}

// call performs one API request and converts a non-OK response into an error.
func call(socket, method, role, profile string) (control.Response, error) {
	response, err := control.Call(socket, control.Request{
		Version: control.APIVersion,
		Method:  method,
		Role:    role,
		Profile: profile,
	})
	if err != nil {
		return control.Response{}, err
	}
	if !response.OK {
		return control.Response{}, fmt.Errorf("%s", response.Error)
	}
	return response, nil
}

// writeSnapshot prints the machine-readable snapshot for --json modes.
func writeSnapshot(snapshot *control.Snapshot) error {
	if snapshot == nil {
		return nil
	}
	return json.NewEncoder(os.Stdout).Encode(snapshot)
}

// resolvedDiagnosticsHostSources maps the serve flag to the collector
// switch: nil (packaged service) means true, an explicit false disables the
// ambient host collectors for hermetic test runs.
func resolvedDiagnosticsHostSources(value *bool) bool {
	return value == nil || *value
}

// serveOptions carries the serve configuration so both the console command
// and the Windows service hosting drive the same core startup path.
type serveOptions struct {
	socket              string
	toadBinary          string
	configDir           string
	ownershipConfig     string
	legacyVPNConfig     string
	endpointProviderDir string
	leshyPublicationDir string
	stateDir            string
	autoRecovery        bool
	configs             []string
	// Development/test-only runtime-path overrides (U5). Empty keeps the
	// production default for that surface.
	leshyConfig  string
	routingDir   string
	bypassConfig string
	// 09G-W3.1: the live role lifecycle roots (serve flags; the packaged
	// Windows service derives them from ProgramData).
	roleStateDir string
	secretsDir   string
	// diagnosticsHostSources nil keeps the production default (true); the
	// console serve flag parses an explicit bool, the packaged service
	// leaves it nil so a zero value can never flip production behavior.
	diagnosticsHostSources *bool
	// leshyReload false (development/test serve only) disables the real
	// "systemctl restart leshy.service" after routing/bypass writes; the
	// packaged service never sets it, so production keeps the restart.
	leshyReload *bool
	// leshyReloadCommand (development/test serve only) replaces the system
	// service restart with an explicit command; the harness-owned Leshy
	// child is then restarted through the product reload seam. The packaged
	// service never sets it.
	leshyReloadCommand string
	// startupLeshyObserver is a unit-test-only source of systemd/process
	// facts. Packaged startup leaves it nil and uses the Linux readers.
	startupLeshyObserver control.StartupLeshyObserver
	// launcher is a unit-test-only role process seam. Packaged startup always
	// uses ExecLauncher so production role processes remain real child processes.
	launcher control.Launcher
	// startupFailureSnapshot lets startup recovery tests verify the closed
	// admission state before the test manager is shut down.
	startupFailureSnapshot func(control.Snapshot)
	// managedInterfaceVerifier is a unit-test-only platform seam. Packaged
	// startup uses the real NetworkManager ownership verifier.
	managedInterfaceVerifier platform.ManagedInterfaceVerifier
	// beforeDesiredStateRestore is a unit-test-only ordering hook used to wait
	// for the host's asynchronous underlay observer before a synthetic Toad is
	// launched. Packaged startup leaves it nil.
	beforeDesiredStateRestore func(context.Context, *control.Manager) error
	// leshyStartupGateSocket is a test-only override; the packaged service uses
	// the product default under /run/kikimora.
	leshyStartupGateSocket string
	// onReady, when set, fires exactly once when the control socket is bound
	// and protected (08D1 §31.22). The Windows service host turns it into the
	// SCM Running report; console serve leaves it nil.
	onReady func()
}

// defaultRouteManager hands out the platform route writer; a package-level
// factory var so the R8B §2.8b runServe ordering test can observe every
// handout without touching the production path.
var defaultRouteManager = platform.DefaultRouteManager

func runServe(ctx context.Context, opts serveOptions) (runErr error) {
	ctx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	// One packaged StateDir must have one core (08D1 §31.15): the OS lifetime
	// lock is taken before any transition/marker/checkpoint state is read. A
	// development core without a state dir starts unlocked; managed selected
	// routing stays unavailable in that mode by contract.
	// 09G-W4.4: the desired-state store is constructed before the manager so
	// the profile-switch journal can be recovered while no manager exists yet
	// (its recovery validates profile/role identity straight from disk).
	var desiredStore control.DesiredStateStore
	if opts.stateDir != "" {
		coreLock, err := lockfile.Acquire(filepath.Join(opts.stateDir, "core.lock"))
		if err != nil {
			return fmt.Errorf("another core already owns this state directory: %w", err)
		}
		defer coreLock.Close()
		// PC8A §1.4: a surviving profile-composition undo journal means the
		// previous composition did not reach its commit point. Roll it back
		// to the exact original images BEFORE any role TOML or registry is
		// loaded, so the manager reads one coherent old-or-committed set.
		if err := config.RecoverProfileCompositionUndo(opts.stateDir, opts.configDir); err != nil {
			return fmt.Errorf("recover the profile composition undo journal: %w", err)
		}
		if err := control.RecoverRoleConfigUpdateJournal(opts.stateDir, opts.configDir, opts.secretsDir); err != nil {
			return fmt.Errorf("recover the connected role configuration update: %w", err)
		}
		desiredStore = control.FileDesiredStateStore{Path: filepath.Join(opts.stateDir, "desired.json")}
		// 09G-W4.4: a surviving profile-switch journal means an A->B switch
		// was interrupted. Finish or roll it back BEFORE any role/profile
		// state is loaded; the route repair itself stays with the existing
		// selected-route checkpoint startup recovery.
		bypassPath := opts.bypassConfig
		if bypassPath == "" {
			bypassPath = config.DefaultBypassPath()
		}
		if err := control.RecoverProfileSwitchJournal(
			ctx,
			opts.stateDir,
			opts.configDir,
			bypassPath,
			desiredStore,
		); err != nil {
			return fmt.Errorf("recover profile switch: %w", err)
		}
	}
	preparedConfigs, err := control.PrepareManagedRoleLifecycleStartup(
		opts.configDir, opts.stateDir, opts.routingDir, opts.configs,
	)
	if err != nil {
		return fmt.Errorf("prepare managed role lifecycle: %w", err)
	}
	opts.configs = preparedConfigs
	var launcher control.Launcher = control.ExecLauncher{Binary: opts.toadBinary, LegacyVPNConfig: opts.legacyVPNConfig, ProviderDir: opts.endpointProviderDir}
	if opts.launcher != nil {
		launcher = opts.launcher
	}
	// Production Plan B2 order (packet §5.3): construct with deferred managed
	// restore, then run the whole managed-authority startup sequence —
	// transition recovery, fresh committed-state load, the auth rule, the
	// committed-state restore and the fatal Leshy config gate. Any earlier
	// error prevents the reconciler and Serve from ever starting.
	manager, err := control.NewManagerWithConfigDir(opts.configDir, opts.configs, launcher, opts.socket, opts.legacyVPNConfig, opts.endpointProviderDir)
	if err != nil {
		return err
	}
	if opts.managedInterfaceVerifier != nil {
		manager.SetManagedInterfaceVerifier(opts.managedInterfaceVerifier)
	}
	if opts.startupLeshyObserver != nil {
		manager.SetStartupLeshyObserver(opts.startupLeshyObserver)
	}
	if desiredStore != nil {
		manager.SetDesiredStateStore(desiredStore)
	}
	// A failed shutdown teardown must never vanish into a discarded defer
	// return: the operator (and the acceptance harness) needs the failing
	// step named (T1R §7.4 failure evidence).
	defer func() {
		if closeErr := manager.Close(); closeErr != nil {
			fmt.Fprintf(os.Stderr, "kikimora-core: shutdown teardown: %v\n", closeErr)
		}
	}()
	defer func() {
		if runErr != nil && opts.startupFailureSnapshot != nil {
			opts.startupFailureSnapshot(manager.Snapshot())
		}
	}()
	var controlServeDone chan error
	controlServeDoneReceived := false
	defer func() {
		if controlServeDone == nil || controlServeDoneReceived {
			return
		}
		cancelRun()
		serveErr := <-controlServeDone
		controlServeDoneReceived = true
		if serveErr != nil && ctx.Err() == nil {
			runErr = errors.Join(runErr, fmt.Errorf("serve the bootstrap control socket: %w", serveErr))
		}
	}()

	// The runtime paths must be final before StartupManagedAuthority: its
	// transition recovery reads/writes the generated Leshy config. Production
	// defaults stay untouched when the development overrides are empty; the
	// publication root reaches both the Manager and the FileBridge below.
	if err := manager.SetRuntimePaths(control.RuntimePaths{
		LeshyConfig:      opts.leshyConfig,
		RoutingDir:       opts.routingDir,
		BypassConfig:     opts.bypassConfig,
		LeshyPublication: opts.leshyPublicationDir,
		RoleStateRoot:    opts.roleStateDir,
		SecretsDir:       opts.secretsDir,
	}); err != nil {
		return err
	}
	// Durable handover fences are restored as part of StartupManagedAuthority.
	// Wire the single platform writer first so that recovery can install those
	// fences before any route mutation or reconciler starts.
	routeManager, executor := defaultRouteManager()
	manager.SetSelectedRouteWriter(routeManager)
	// Bind the private Leshy gate before managed startup recovery. A Leshy
	// ExecStartPre already waiting from an interrupted boot can then remain
	// fail-closed until startup proves route authority or an exact handover
	// attempt authorizes one new invocation.
	gateSocket := opts.leshyStartupGateSocket
	if gateSocket == "" {
		gateSocket = control.DefaultLeshyStartupGateAddress
	}
	gateDone, err := manager.StartLeshyStartupGate(ctx, gateSocket)
	if err != nil {
		return fmt.Errorf("start the private Leshy startup gate: %w", err)
	}
	gateResult := make(chan error, 1)
	go func() {
		gateErr := <-gateDone
		if ctx.Err() == nil {
			if gateErr == nil {
				gateErr = fmt.Errorf("the private Leshy startup gate stopped unexpectedly")
			}
			cancelRun()
		}
		gateResult <- gateErr
	}()
	defer func() {
		cancelRun()
		gateErr := <-gateResult
		if gateErr != nil && !errors.Is(gateErr, context.Canceled) {
			runErr = errors.Join(runErr, fmt.Errorf("private Leshy startup gate: %w", gateErr))
		}
	}()

	// ExecStartPost waits for this socket before systemd may start Leshy. Bind
	// it now, while recovery is still in progress, and expose only read-only
	// bootstrap calls until all startup proofs have completed.
	manager.SetStartupBootstrapReadOnly(true)
	controlServeDone = make(chan error, 1)
	controlSocketBound := make(chan struct{})
	go func() {
		controlServeDone <- control.ServeWithReady(ctx, opts.socket, manager, func() {
			close(controlSocketBound)
		})
	}()
	select {
	case <-controlSocketBound:
	case serveErr := <-controlServeDone:
		controlServeDoneReceived = true
		return fmt.Errorf("bind the bootstrap control socket: %w", serveErr)
	case <-ctx.Done():
		return ctx.Err()
	}

	// A hermetic test core must never restart the host's real Leshy unit:
	// --leshy-reload=false (development serve only) swaps the restart for a
	// no-op hook. The packaged service leaves the pointer nil.
	if opts.leshyReload != nil && !*opts.leshyReload {
		manager.SetLeshyReloadHook(func(context.Context) error { return nil })
	}
	// --leshy-reload-command (development/test serve only) replaces the system
	// service restart with an explicit command so a harness-owned Leshy child
	// is restarted through the PRODUCT reload seam: the live policy
	// transactions invoke exactly this hook (AUD2B §3.5), so a DNS probe after
	// the API answer proves the running router reloaded, never a reload the
	// harness performed outside the product path.
	if opts.leshyReloadCommand != "" {
		command := opts.leshyReloadCommand
		manager.SetLeshyReloadHook(func(ctx context.Context) error {
			return exec.CommandContext(ctx, command).Run()
		})
	}

	if _, err := manager.StartupManagedAuthority(opts.stateDir); err != nil {
		return err
	}
	if err := manager.LoadPendingStopRequest(); err != nil {
		return fmt.Errorf("restore pending DisconnectAll request: %w", err)
	}
	if opts.stateDir == "" {
		// Development core: no committed authority to gate on; keep the
		// historical best-effort config render.
		if regenErr := manager.RegenerateLeshyConfig(); regenErr != nil {
			fmt.Fprintln(os.Stderr, "kikimora-core: leshy config:", regenErr)
		}
	}

	if opts.stateDir != "" {
		if diagErr := manager.SetDiagnosticsDir(filepath.Join(opts.stateDir, "diagnostics")); diagErr != nil {
			fmt.Fprintln(os.Stderr, "kikimora-core: diagnostics:", diagErr)
		} else {
			if hostErr := manager.SetDiagnosticsHostSources(resolvedDiagnosticsHostSources(opts.diagnosticsHostSources)); hostErr != nil {
				fmt.Fprintln(os.Stderr, "kikimora-core: diagnostics host sources:", hostErr)
			}
			manager.StartDiagnostics(ctx)
		}
	}

	// Production Plan B4: the snapshot diagnostics carry the committed
	// generation and the activation fingerprint. Both were set by
	// RestoreCommittedManagedState from the post-recovery descriptor (P1-1);
	// overwriting the fingerprint with an empty value here would lose it on
	// every managed restart.

	// R8B 2.8 (2026-11-17 residual audit): lifecycle ownership and the
	// persisted desired/default policy load+validate BEFORE the reconciler —
	// the authority must never become Ready over a contradiction (non-direct
	// bypass owner desired=false while siblings stay desired, or desired=true
	// outside the active profile). The PROCESS application runs after the
	// reconciler proof; the read-only intent preparation (all-off dormancy)
	// happens here so the reconciler never proofs over a contradiction.
	goOwnsLifecycle := false
	if opts.ownershipConfig != "" {
		ownership, err := config.LoadOwnership(opts.ownershipConfig)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// The atomic ownership file is the global cutover gate. An install
			// that has not created it yet keeps legacy ownership, so recovery
			// stays disabled until the operator stages the file.
		case err != nil:
			return err
		default:
			goOwnsLifecycle = ownership.RoutingOwner == "go" && ownership.TunnelOwner == "go"
			if opts.autoRecovery && !goOwnsLifecycle {
				return fmt.Errorf("automatic recovery requires routing_owner=go and tunnel_owner=go")
			}
			// The installed service intentionally omits a mutable feature flag.
			// Once the ownership file reaches go+go, that file is the single
			// global cutover gate and enables bounded recovery for all roles.
			if goOwnsLifecycle {
				opts.autoRecovery = true
			}
		}
	} else if opts.autoRecovery {
		return fmt.Errorf("--auto-recovery requires --ownership-config")
	}
	manager.SetAutomaticRecovery(opts.autoRecovery)

	// Lifecycle replay must run before desired/default/profile validation. The
	// setters below only install dependencies; the background reconciler starts
	// later, after the replay and desired-state preparation both succeed.
	manager.SetRecoveryDriver(control.NewRecoveryDriver(manager, control.RecoveryServices{
		Routes:   routeManager,
		Executor: executor,
		Resolver: endpoint.NetResolver{},
		Leshy:    leshy.FileBridge{Dir: opts.leshyPublicationDir},
	}))
	if err := manager.ResumeManagedRoleRetirements(ctx); err != nil {
		return fmt.Errorf("resume managed role retirements: %w", err)
	}
	if err := manager.ValidateProfileDefaults(); err != nil {
		return fmt.Errorf("validate profile defaults after managed lifecycle replay: %w", err)
	}

	var pendingDesired *control.PersistedDesiredState
	desiredExisted := false
	if desiredStore != nil && goOwnsLifecycle {
		desired, loadErr := desiredStore.Load(context.Background())
		switch {
		case loadErr == nil:
			desiredExisted = true
			desired = manager.DesiredForStartup(desired)
			pendingDesired = &desired
			// 09G-W4.1: whatever strict bypass.conf recovery proved as the
			// effective owner becomes the ACTIVE profile's preference before
			// the desired/default policy is validated. Inactive profile
			// preferences are untouched.
			if err := manager.ReconcileActiveProfileDefault(desired); err != nil {
				return fmt.Errorf("reconcile active profile default: %w", err)
			}
			if err := manager.ValidateStartupDesiredPolicy(desired); err != nil {
				return fmt.Errorf("validate the persisted desired/default policy: %w", err)
			}
			// R8B 2.8: all-off dormancy is decided before the reconciler so
			// the restored synthetic bypass evidence drains instead of
			// resuming a handover toward a disabled owner.
			if err := manager.PrepareStartupRoutingIntent(desired); err != nil {
				return fmt.Errorf("prepare the startup routing intent: %w", err)
			}
		case control.IsDesiredStateMissing(loadErr):
			// Missing desired.json: every role disabled — the safe all-off.
			// A non-direct bypass owner stays dormant and its synthetic
			// evidence drains; nothing activates it (R8B 2.8).
			missing := manager.DesiredForStartup(control.PersistedDesiredState{ActiveProfile: "default"})
			if err := manager.ReconcileActiveProfileDefault(missing); err != nil {
				return fmt.Errorf("reconcile active profile default (missing desired.json): %w", err)
			}
			if err := manager.ValidateStartupDesiredPolicy(missing); err != nil {
				return fmt.Errorf("validate the persisted desired/default policy (missing desired.json): %w", err)
			}
			if err := manager.PrepareStartupRoutingIntent(missing); err != nil {
				return fmt.Errorf("prepare the startup routing intent (missing desired.json): %w", err)
			}
			manager.SetDesiredStateStatus("missing; all roles disabled")
			// The initial reconciler proof is independent of desired/default
			// consistency. Apply the synthesized all-off state after that proof
			// so it publishes the second proof before route authority can open.
			pendingDesired = &missing
		default:
			return fmt.Errorf("load desired state: %w", loadErr)
		}
	} else if desiredStore != nil && !goOwnsLifecycle {
		manager.SetDesiredStateStatus("not restored: lifecycle ownership is not Go")
	}
	if opts.stateDir != "" {
		if pendingDesired != nil {
			if err := manager.PrepareStartupModeTransition(*pendingDesired); err != nil {
				return fmt.Errorf("prepare the startup mode transition: %w", err)
			}
		}
		allOff := pendingDesired != nil
		if pendingDesired != nil {
			for _, enabled := range pendingDesired.Roles {
				if enabled {
					allOff = false
					break
				}
			}
		}
		if !allOff {
			if err := manager.CompleteStartupModeTransition(); err != nil {
				return fmt.Errorf("complete the startup mode/config gate after policy preparation: %w", err)
			}
		}
	}

	// R8B 2.8: an all-off startup drains the dormant owner's restored
	// synthetic bypass evidence BEFORE the reconciler — "restored bypass
	// row/park in all-off → drained before route-authority Ready". The drain
	// needs only the selected-route writer installed above; no process
	// starts and no role enables.
	if err := manager.CompleteStartupBypassDrain(ctx); err != nil {
		return err
	}
	// The selected-route reconciler must exist before route events and
	// startup resume can request recovery (08D1 §10): it owns the 10-second
	// safety audit, the native event handling and the route-authority gate.
	reconcilerReady := manager.StartSelectedRouteReconciler(ctx)
	if reconcilerReady != nil {
		// Production Plan B3: readiness is not reported until the initial
		// route-authority proof succeeded. A failed proof fails startup
		// closed instead of serving a half-restored writer.
		select {
		case proofErr := <-reconcilerReady:
			if proofErr != nil {
				return fmt.Errorf("route authority proof failed: %w", proofErr)
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	// Start the single bypass retry executor only after writer/checkpoint restore
	// and the initial kernel proof. Desired/default consistency still holds the
	// external authority gate closed until the validated intent is published.
	manager.StartBypassRecoveryExecutor(ctx)

	// R8B 2.8: the desired-state PROCESS application runs after the
	// reconciler is installed and its initial proof succeeded. The read-only
	// ownership/desired load+validation and the all-off intent preparation
	// already ran BEFORE the reconciler (below, before the writer install).
	if opts.beforeDesiredStateRestore != nil {
		if err := opts.beforeDesiredStateRestore(ctx, manager); err != nil {
			return fmt.Errorf("before desired-state restore: %w", err)
		}
	}
	if pendingDesired != nil {
		if err := manager.RestoreDesiredState(context.Background(), *pendingDesired); err != nil {
			return fmt.Errorf("restore desired state: %w", err)
		}
		if !desiredExisted {
			manager.SetDesiredStateStatus("missing; all roles disabled")
		}
	}
	deferredStartupRoles, err := manager.CompleteStartupDirectOwnerConnectRole(ctx)
	if err != nil {
		return fmt.Errorf("complete direct-to-owner ConnectRole/ConnectAll recovery: %w", err)
	}
	if err := manager.CompleteStartupProfileDefault(ctx); err != nil {
		return fmt.Errorf("complete set-profile-default recovery: %w", err)
	}
	if err := manager.StartDeferredStartupRoles(ctx, deferredStartupRoles); err != nil {
		return fmt.Errorf("start remaining roles from the recovered ConnectAll target: %w", err)
	}
	if request, _ := manager.PendingStopRequestSnapshot(); request != nil {
		if err := manager.DisconnectAll(); err != nil {
			return fmt.Errorf("complete pending DisconnectAll request %s: %w", request.ID, err)
		}
	}
	if err := manager.FinalizeManagedRoleRetirements(ctx); err != nil {
		return fmt.Errorf("finalize managed role retirement proofs: %w", err)
	}
	manager.MarkStartupReady()
	if opts.onReady != nil {
		opts.onReady()
	}
	serveErr := <-controlServeDone
	controlServeDoneReceived = true
	return errors.Join(serveErr, finalizeShutdown(manager))
}

// finalizeShutdown picks the shutdown semantics once the control loop has
// stopped. A restart marker (touched by the restart orchestration before
// "systemctl restart") means the stop is transient: manager.Close() keeps the
// fail-closed parks so the replacement process reconstructs them. An ordinary
// stop must release the network exactly like DisconnectAll.
func finalizeShutdown(manager *control.Manager) error {
	if _, err := os.Stat(control.RestartMarkerPath()); err == nil {
		return nil
	}
	// Production Plan B6: the graceful release is bounded. A timeout is a
	// non-clean shutdown, not a silent success.
	releaseCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := manager.ReleaseProduct(releaseCtx); err != nil {
		fmt.Fprintf(os.Stderr, "kikimora-core: graceful network release: %v\n", err)
		return fmt.Errorf("graceful network release: %w", err)
	}
	return nil
}

// clearStaleRestartMarker runs at daemon startup: a marker left behind by a
// crashed or OOM-killed daemon (or by packaging scripts that stopped the
// service without it) would turn the NEXT ordinary stop into a fail-closed
// stop with no daemon left to lift the parks. At startup there is no
// in-flight restart to protect, so a marker here is always stale.
func clearStaleRestartMarker() {
	if err := os.Remove(control.RestartMarkerPath()); err == nil {
		fmt.Fprintln(os.Stderr, "kikimora-core: removed a stale restart marker left by a previous run")
	}
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	socket := fs.String("socket", control.DefaultAddress, "local control endpoint")
	toadBinary := fs.String("toad-binary", "kikimora-toad", "kikimora-toad executable")
	configDir := fs.String("config-dir", "", "directory containing per-Toad TOML configs")
	ownershipConfig := fs.String("ownership-config", "", "installation ownership TOML")
	legacyVPNConfig := fs.String("legacy-vpn-config", "", "original shared vpn.conf")
	endpointProviderDir := fs.String("endpoint-provider-dir", "/usr/local/libexec/kikimora/endpoint-providers", "legacy endpoint-provider directory")
	leshyPublicationDir := fs.String("leshy-publication-dir", "/run/kikimora/leshy/vpn", "directory for role publication state")
	stateDir := fs.String("state-dir", "", "persistent core state directory")
	autoRecovery := fs.Bool("auto-recovery", false, "enable controlled recovery after ownership cutover")
	// Development/test runtime-path overrides (U5): a hermetic UI/core test
	// points every mutable surface at its temporary root.
	leshyConfig := fs.String("leshy-config", "", "generated Leshy router configuration path (development/test)")
	routingDir := fs.String("routing-dir", "", "Leshy routing-list directory (development/test)")
	bypassConfig := fs.String("bypass-config", "", "bypass decision file path (development/test)")
	leshyStartupGateSocket := fs.String("leshy-startup-gate-socket", "", "private Leshy startup gate socket path (development/test)")
	// 09G-W3.1: the live role lifecycle roots. Production sets them through
	// the packaged service arguments; an empty value keeps the platform
	// default.
	roleStateDir := fs.String("role-state-dir", "", "mutable per-role state root")
	secretsDir := fs.String("secrets-dir", "", "core-owned per-role secret directory")
	diagnosticsHostSources := fs.Bool("diagnostics-host-sources", true, "collect journal/event-log/network state in diagnostics (development/test)")
	leshyReload := fs.Bool("leshy-reload", true, "restart the system Leshy service after routing/bypass writes (development/test)")
	leshyReloadCommand := fs.String("leshy-reload-command", "", "run this command instead of the system Leshy restart after routing/bypass writes (development/test)")
	var paths configPaths
	fs.Var(&paths, "config", "per-Toad TOML config; repeat for each managed Toad")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *configDir != "" {
		configs, err := configsFromDir(*configDir)
		if err != nil {
			return fmt.Errorf("read config directory: %w", err)
		}
		paths = append(paths, configs...)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	clearStaleRestartMarker()
	return runServe(ctx, serveOptions{
		socket:                 *socket,
		toadBinary:             *toadBinary,
		configDir:              *configDir,
		ownershipConfig:        *ownershipConfig,
		legacyVPNConfig:        *legacyVPNConfig,
		endpointProviderDir:    *endpointProviderDir,
		leshyPublicationDir:    *leshyPublicationDir,
		stateDir:               *stateDir,
		autoRecovery:           *autoRecovery,
		configs:                paths,
		leshyConfig:            *leshyConfig,
		routingDir:             *routingDir,
		bypassConfig:           *bypassConfig,
		leshyStartupGateSocket: *leshyStartupGateSocket,
		roleStateDir:           *roleStateDir,
		secretsDir:             *secretsDir,
		diagnosticsHostSources: diagnosticsHostSources,
		leshyReload:            leshyReload,
		leshyReloadCommand:     *leshyReloadCommand,
	})
}

// waitStartup polls the control endpoint until the core reports application
// readiness (08D1 §31.22): the socket is reachable, startup_ready is true and
// no leshy-mode transition is in flight. It never changes desired state,
// routes or mode; it exits nonzero on timeout so a packaged dependent service
// (ExecStartPre) never starts against a half-restored authority.
func waitStartup(args []string) error {
	fs := flag.NewFlagSet("wait-startup", flag.ContinueOnError)
	socket := fs.String("socket", control.DefaultAddress, "local control endpoint")
	timeout := fs.Duration("timeout", 30*time.Second, "give up after this duration")
	if err := fs.Parse(args); err != nil {
		return err
	}
	deadline := time.Now().Add(*timeout)
	for {
		response, err := control.Call(*socket, control.Request{Version: control.APIVersion, Method: "Snapshot"})
		if err == nil && response.OK && response.Snapshot != nil {
			snap := response.Snapshot
			// Production Plan B5: managed mode additionally requires the
			// route-authority proof; local mode does not depend on it.
			if snap.StartupReady && snap.ModeTransition == "none" &&
				(!snap.ManagedMode || snap.RouteAuthorityReady) {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("kikimora-core did not report startup readiness within %s", *timeout)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// waitLeshyStartup is the private systemd ExecStartPre gate. The core keeps
// wait-startup strict for every other caller; this endpoint can authorize one
// journal-bound handover invocation without publishing route readiness.
func waitLeshyStartup(args []string) error {
	fs := flag.NewFlagSet("wait-leshy-startup", flag.ContinueOnError)
	socket := fs.String("socket", control.DefaultLeshyStartupGateAddress, "private Leshy startup gate")
	timeout := fs.Duration("timeout", 30*time.Second, "give up after this duration")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return control.WaitForLeshyStartup(*socket, *timeout)
}

// waitStartupBarrier is the authenticated, read-only Core ExecStartPost gate.
// It delays the systemd Before=leshy.service ordering until route proof is
// complete or a scoped startup-recovery permit has been prepared.
func waitStartupBarrier(args []string) error {
	fs := flag.NewFlagSet("wait-startup-barrier", flag.ContinueOnError)
	socket := fs.String("socket", control.DefaultLeshyStartupGateAddress, "private Core startup barrier socket")
	timeout := fs.Duration("timeout", 75*time.Second, "give up after this duration")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return control.WaitForCoreStartupBarrier(*socket, *timeout)
}

func status(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	socket := fs.String("socket", control.DefaultAddress, "local control endpoint")
	jsonFlag := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	response, err := call(*socket, "Snapshot", "", "")
	if err != nil {
		return err
	}
	if *jsonFlag {
		return writeSnapshot(response.Snapshot)
	}
	snapshot := response.Snapshot
	if snapshot == nil {
		return fmt.Errorf("core returned no snapshot")
	}
	fmt.Printf("core state: %s\n", snapshot.CoreState)
	fmt.Printf("aggregate state: %s\n", snapshot.AggregateState)
	fmt.Printf("roles:\n")
	for _, r := range snapshot.Roles {
		fmt.Printf("  %s: %s (%s) - %s\n", r.ID, r.State, r.Protocol, r.Reason)
	}
	return nil
}

// diagnosticsCmd controls the rolling capture that the desktop toggle uses.
func diagnosticsCmd(args []string) error {
	fs := flag.NewFlagSet("diagnostics", flag.ContinueOnError)
	socket := fs.String("socket", control.DefaultAddress, "local control endpoint")
	jsonFlag := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	action := "status"
	if fs.NArg() > 0 {
		action = fs.Arg(0)
	}
	switch action {
	case "on", "off":
		enabled := action == "on"
		response, err := control.Call(*socket, control.Request{
			Version: control.APIVersion,
			Method:  "SetDiagnosticsCapture",
			Enabled: &enabled,
		})
		if err != nil {
			return err
		}
		if !response.OK {
			return fmt.Errorf("%s", response.Error)
		}
		status, _ := json.MarshalIndent(captureOf(response.Snapshot), "", "  ")
		fmt.Println(string(status))
		return nil
	case "status":
		response, err := call(*socket, "GetDiagnosticsSnapshot", "", "")
		if err != nil {
			return err
		}
		capture := captureOf(response.Snapshot)
		if *jsonFlag {
			data, _ := json.MarshalIndent(capture, "", "  ")
			fmt.Println(string(data))
			return nil
		}
		if capture == nil {
			fmt.Println("diagnostics capture is not configured on this host")
			return nil
		}
		fmt.Printf("enabled: %t\n", capture.Enabled)
		fmt.Printf("directory: %s\n", capture.Directory)
		fmt.Printf("bytes: %d\n", capture.Bytes)
		if !capture.LastRun.IsZero() {
			fmt.Printf("last run: %s\n", capture.LastRun.Format(time.RFC3339))
		}
		if capture.LastError != "" {
			fmt.Printf("last error: %s\n", capture.LastError)
		}
		for _, file := range capture.Files {
			fmt.Printf("  %s %d bytes\n", file.Name, file.Size)
		}
		return nil
	case "bundle":
		response, err := call(*socket, "CreateDiagnosticsBundle", "", "")
		if err != nil {
			return err
		}
		fmt.Println(response.Message)
		return nil
	default:
		return fmt.Errorf("unknown diagnostics action %q (want on, off, status or bundle)", action)
	}
}

func captureOf(snapshot *control.Snapshot) *diagnostics.Status {
	if snapshot == nil || snapshot.Diagnostics == nil {
		return nil
	}
	return snapshot.Diagnostics.Capture
}

func printHumanSnapshot(snapshot *control.Snapshot) error {
	if snapshot == nil {
		return fmt.Errorf("core returned no snapshot")
	}
	fmt.Printf("revision: %d\n", snapshot.Revision)
	fmt.Printf("core state: %s\n", snapshot.CoreState)
	fmt.Printf("aggregate state: %s\n", snapshot.AggregateState)
	fmt.Printf("roles:\n")
	for _, r := range snapshot.Roles {
		fmt.Printf("  %s: %s (%s) desired=%t route_ready=%t generation=%d pid=%d - %s\n",
			r.ID, r.State, r.Protocol, r.DesiredEnabled, r.RouteReady, r.Generation, r.PID, r.Reason)
	}
	return nil
}

// watch exposes the same revisioned Subscribe stream used by GUI clients.
// It reconnects after core/socket restarts so the console remains a useful
// long-lived observer across lifecycle acceptance events.
func watch(args []string) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	socket := fs.String("socket", control.DefaultAddress, "local control endpoint")
	jsonFlag := fs.Bool("json", false, "output one JSON snapshot per line")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	for {
		err := control.Subscribe(ctx, *socket, control.Request{
			Version: control.APIVersion,
			ID:      "watch",
			Method:  "Subscribe",
		}, func(response control.Response) error {
			if response.Snapshot == nil {
				return fmt.Errorf("core returned no snapshot")
			}
			if *jsonFlag {
				return writeSnapshot(response.Snapshot)
			}
			return printHumanSnapshot(response.Snapshot)
		})
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "kikimora-core: watch disconnected: %v; reconnecting\n", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// aggregateCommand maps the legacy start/stop verbs to ConnectAll/DisconnectAll.
func aggregateCommand(method string, args []string) error {
	fs := flag.NewFlagSet(method, flag.ContinueOnError)
	socket := fs.String("socket", control.DefaultAddress, "local control endpoint")
	if err := fs.Parse(args); err != nil {
		return err
	}
	response, err := call(*socket, method, "", "")
	if err != nil {
		return err
	}
	return writeSnapshot(response.Snapshot)
}

// roleCommand maps connect/disconnect/retry to the per-role API.
func roleCommand(method string, args []string) error {
	fs := flag.NewFlagSet(method, flag.ContinueOnError)
	socket := fs.String("socket", control.DefaultAddress, "local control endpoint")
	role := fs.String("role", "", "Toad name")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *role == "" {
		return fmt.Errorf("-role is required")
	}
	response, err := call(*socket, method, *role, "")
	if err != nil {
		return err
	}
	return writeSnapshot(response.Snapshot)
}

func restart(args []string) error {
	fs := flag.NewFlagSet("restart", flag.ContinueOnError)
	socket := fs.String("socket", control.DefaultAddress, "local control endpoint")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if _, err := call(*socket, "DisconnectAll", "", ""); err != nil {
		return err
	}
	response, err := call(*socket, "ConnectAll", "", "")
	if err != nil {
		return err
	}
	return writeSnapshot(response.Snapshot)
}

func interfaces(args []string) error {
	fs := flag.NewFlagSet("interfaces", flag.ContinueOnError)
	socket := fs.String("socket", control.DefaultAddress, "local control endpoint")
	jsonFlag := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	response, err := call(*socket, "Snapshot", "", "")
	if err != nil {
		return err
	}
	if *jsonFlag {
		return writeSnapshot(response.Snapshot)
	}
	snapshot := response.Snapshot
	if snapshot == nil {
		return fmt.Errorf("core returned no snapshot")
	}
	fmt.Printf("interfaces:\n")
	for _, r := range snapshot.Roles {
		iface := r.Interface
		if iface.Name == "" {
			fmt.Printf("  %s: <none>\n", r.ID)
			continue
		}
		fmt.Printf("  %s: %s (ifindex=%d, mtu=%d)\n", r.ID, iface.Name, iface.IfIndex, iface.MTU)
	}
	return nil
}

func profiles(args []string) error {
	if len(args) > 0 && args[0] == "use" {
		return profilesUse(args[1:])
	}
	fs := flag.NewFlagSet("profiles", flag.ContinueOnError)
	socket := fs.String("socket", control.DefaultAddress, "local control endpoint")
	jsonFlag := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	response, err := call(*socket, "Snapshot", "", "")
	if err != nil {
		return err
	}
	if *jsonFlag {
		return writeSnapshot(response.Snapshot)
	}
	snapshot := response.Snapshot
	if snapshot == nil {
		return fmt.Errorf("core returned no snapshot")
	}
	fmt.Printf("profiles: default\n")
	fmt.Printf("roles:\n")
	for _, r := range snapshot.Roles {
		fmt.Printf("  %s (%s)\n", r.ID, r.Protocol)
	}
	return nil
}

func profilesUse(args []string) error {
	fs := flag.NewFlagSet("profiles use", flag.ContinueOnError)
	socket := fs.String("socket", control.DefaultAddress, "local control endpoint")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("profile name is required")
	}
	response, err := call(*socket, "SetActiveProfile", "", fs.Arg(0))
	if err != nil {
		return err
	}
	return writeSnapshot(response.Snapshot)
}

func version(args []string) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	fmt.Printf("kikimora-core version %s\n", coreVersion)
	fmt.Printf("backend: real\n")
	return nil
}

func help(args []string) error {
	fs := flag.NewFlagSet("help", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	usage()
	return nil
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: kikimora-core <command> [options]")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "Commands:")
	fmt.Fprintln(os.Stderr, "  serve [--socket PATH] [--toad-binary PATH] [--ownership-config PATH] [--legacy-vpn-config PATH] [--endpoint-provider-dir PATH] [--leshy-publication-dir PATH] [--state-dir PATH] [--leshy-startup-gate-socket PATH] [--auto-recovery] --config FILE [--config FILE ...]")
	fmt.Fprintln(os.Stderr, "    Start the core daemon.")
	fmt.Fprintln(os.Stderr, "  recover-interrupted-role-update --state-dir PATH --config-dir PATH --confirm-disconnect-all")
	fmt.Fprintln(os.Stderr, "    Queue an explicit all-off recovery for an unproved connected-role rollback.")
	fmt.Fprintln(os.Stderr, "  service install|uninstall|start|stop")
	fmt.Fprintln(os.Stderr, "    Manage the Windows service hosting the core (windows only).")
	fmt.Fprintln(os.Stderr, "  status [--socket PATH] [--json]")
	fmt.Fprintln(os.Stderr, "    Show core status.")
	fmt.Fprintln(os.Stderr, "  wait-startup [--socket PATH] [--timeout DURATION]")
	fmt.Fprintln(os.Stderr, "    Block until the core reports application readiness (service dependency barrier).")
	fmt.Fprintln(os.Stderr, "  watch [--socket PATH] [--json]")
	fmt.Fprintln(os.Stderr, "    Stream revisioned status and reconnect after core restarts.")
	fmt.Fprintln(os.Stderr, "  start|connect-all|stop|disconnect-all|restart [--socket PATH]")
	fmt.Fprintln(os.Stderr, "    Start all, stop all, or restart all Toads.")
	fmt.Fprintln(os.Stderr, "  connect|disconnect|retry --role NAME [--socket PATH]")
	fmt.Fprintln(os.Stderr, "    Connect, disconnect, or retry a specific Toad.")
	fmt.Fprintln(os.Stderr, "  interfaces [--socket PATH] [--json]")
	fmt.Fprintln(os.Stderr, "    Show interface information for all Toads.")
	fmt.Fprintln(os.Stderr, "  profiles [--socket PATH] [--json]")
	fmt.Fprintln(os.Stderr, "  profiles use NAME [--socket PATH]")
	fmt.Fprintln(os.Stderr, "    List configured roles or select the active profile.")
	fmt.Fprintln(os.Stderr, "  diagnostics on|off|status|bundle [--socket PATH] [--json]")
	fmt.Fprintln(os.Stderr, "    Control the rolling system and product log capture.")
	fmt.Fprintln(os.Stderr, "  version")
	fmt.Fprintln(os.Stderr, "    Show version and backend kind.")
	fmt.Fprintln(os.Stderr, "  help")
	fmt.Fprintln(os.Stderr, "    Show this help.")
}
