//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/control"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const windowsServiceName = "KikimoraCore"

// windowsProgramDataRoot is the crash-safe state root; tests redirect it to a
// temporary directory.
var windowsProgramDataRoot = `C:\ProgramData\Kikimora`

// serviceShutdownBudget bounds the graceful stop before the service reports
// Stopped regardless of pending Toad teardown.
// serviceShutdownBudget bounds the graceful release. 20s used to be tight:
// ReleaseProduct is strictly sequential (5s stop grace per role + resource
// release), and a slow multi-role host could get the process killed
// mid-release, leaving parks and endpoint routes with no service.
const serviceShutdownBudget = 60 * time.Second

// serviceStartupBudget bounds the application-readiness wait (08D1 §31.22):
// Running is reported only after ServeWithReady bound the control socket, so
// a dependent Leshy service never starts against a half-restored authority.
// 30s used to be enough for a warm disk; the first-ever start of a newly
// installed build pays the real-time Defender scan of every payload binary
// plus a cold file copy, which measured past four minutes on a lab VM — the
// budget now covers that cold start.
const serviceStartupBudget = 120 * time.Second

// defaultOwnershipConf is the installed ownership default. The product
// runtime is Go-only: owning routing, tunnels and endpoints out of the box
// makes desired-state restore and bounded automatic recovery work from the
// first boot. An operator who needs the fail-closed migration gate stages
// legacy/external into this file explicitly.
const defaultOwnershipConf = "routing_owner = \"go\"\ntunnel_owner = \"go\"\nendpoint_owner = \"go\"\n"

// ensureOwnershipFile writes the default ownership file when it is missing. It
// never overwrites an operator-staged cutover.
func ensureOwnershipFile(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.WriteFile(path, []byte(defaultOwnershipConf), 0o644)
}

// maybeRunService hosts the core under the Service Control Manager when the
// process was launched by the SCM; it returns true only in that case.
func maybeRunService() bool {
	isService, err := svc.IsWindowsService()
	if err != nil || !isService {
		return false
	}
	if err := svc.Run(windowsServiceName, &kikimoraService{}); err != nil {
		fmt.Fprintf(os.Stderr, "kikimora-core service: %v\n", err)
		os.Exit(1)
	}
	return true
}

type kikimoraService struct {
	// opts overrides the ProgramData defaults; tests inject temporary paths.
	opts *serveOptions
}

// serviceOptions derives the installed-service defaults: crash-safe desired
// state under ProgramData, per-Toad TOMLs from the managed configs directory
// and the toad binary next to the core executable.
func serviceOptions() serveOptions {
	exePath, err := os.Executable()
	exeDir := "."
	if err == nil {
		exeDir = filepath.Dir(exePath)
	}
	opts := serveOptions{
		socket:              control.DefaultAddress,
		toadBinary:          filepath.Join(exeDir, "kikimora-toad.exe"),
		configDir:           filepath.Join(windowsProgramDataRoot, "toads"),
		ownershipConfig:     filepath.Join(windowsProgramDataRoot, "ownership.conf"),
		endpointProviderDir: filepath.Join(windowsProgramDataRoot, "endpoint-providers"),
		leshyPublicationDir: filepath.Join(windowsProgramDataRoot, "leshy", "vpn"),
		// Phase E paths (08D1 §11.3): the crash-safe state lives one level
		// deeper so the privileged credential lands at the documented
		// C:\ProgramData\Kikimora\state\core\control-route-auth.key under the
		// hardened state root.
		stateDir: filepath.Join(windowsProgramDataRoot, "state", "core"),
		// 09G-W3.1: the live role lifecycle roots below the hardened data
		// root (state\toads and secrets; SYSTEM+Administrators only).
		roleStateDir: filepath.Join(windowsProgramDataRoot, "state", "toads"),
		secretsDir:   filepath.Join(windowsProgramDataRoot, "secrets"),
	}
	configs, err := configsFromDir(opts.configDir)
	if err != nil {
		// An absent configs directory means zero managed Toads; the service
		// still starts and serves snapshots with fail-closed empty roles.
		opts.configDir = ""
	} else {
		opts.configs = configs
	}
	return opts
}

func (s *kikimoraService) options() serveOptions {
	if s.opts != nil {
		return *s.opts
	}
	return serviceOptions()
}

// Execute implements svc.Handler: it runs the same core startup path as the
// console serve command, redirects output to a documented file sink and
// honors bounded stop requests.
func (s *kikimoraService) Execute(args []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	const accepts = svc.AcceptStop | svc.AcceptShutdown
	status <- svc.Status{State: svc.StartPending}

	// The MSI registers the service declaratively; the staged restart recovery
	// policy is applied by the service itself on its first SCM start.
	ensureServiceRecovery()

	logFile, err := setupServiceLogging()
	if err != nil {
		return true, 1
	}
	defer logFile.Close()

	// R1 (08D1 post-739e1ab audit): the real installed service migrates the
	// legacy state\ layout into the authoritative state\core layout before any
	// committed mode/generation/auth state is read. The migration runs before
	// the default options (and therefore before runServe acquires state\core's
	// core.lock) and is idempotent. An injected test opts never implicitly
	// migrates the real ProgramData root.
	if s.opts == nil {
		if err := migrateLegacyWindowsCoreState(windowsProgramDataRoot); err != nil {
			fmt.Fprintf(os.Stderr, "kikimora-core: core state migration: %v\n", err)
			return false, 1
		}
	}

	opts := s.options()
	stopReq := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-stopReq
		cancel()
	}()

	// The application-readiness barrier (08D1 §31.22): Running appears only
	// when runServe has bound and protected the control socket. An early
	// failure or a startup timeout reports a service failure instead, so the
	// SCM never starts a dependent Leshy against a dead or partial core.
	ready := make(chan struct{})
	opts.onReady = func() { close(ready) }
	serveErr := make(chan error, 1)
	go func() { serveErr <- runServe(ctx, opts) }()
	select {
	case <-ready:
		status <- svc.Status{State: svc.Running, Accepts: accepts}
	case err := <-serveErr:
		if err != nil {
			// The service sink is the only observable surface for an SCM
			// start: without this line a startup failure is invisible (the
			// SCM logs only the exit code) and undiagnosable.
			fmt.Fprintf(os.Stderr, "kikimora-core service: serve failed: %v\n", err)
			return false, 1
		}
		return false, 0
	case <-time.After(serviceStartupBudget):
		cancel()
		return false, 1
	}

	for {
		select {
		case change := <-req:
			switch change.Cmd {
			case svc.Interrogate:
				status <- change.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				close(stopReq)
				select {
				case <-serveErr:
				case <-time.After(serviceShutdownBudget):
				}
				return false, 0
			default:
				// Unrecognized control request; keep serving.
			}
		case err := <-serveErr:
			// An early serve failure (bad TOML, corrupt state) used to leave
			// the service reporting Running forever: the old code only checked
			// serveErr inside the Stop case, but no Stop ever arrives when the
			// core is dead. Returning drives SCM recovery.
			if err != nil {
				fmt.Fprintf(os.Stderr, "kikimora-core service: serve failed: %v\n", err)
				return false, 1
			}
			return false, 0
		}
	}
}

// ensureServiceRecovery applies the staged restart policy (5s/30s/60s with a
// one-hour failure counter reset) to the registered service. Best-effort: the
// SCM-hosted service runs as LocalSystem and may re-run this on every start.
func ensureServiceRecovery() {
	m, err := mgr.Connect()
	if err != nil {
		return
	}
	defer m.Disconnect()
	service, err := m.OpenService(windowsServiceName)
	if err != nil {
		return
	}
	defer service.Close()
	_ = service.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 60 * time.Second},
	}, 3600)
}

// maxLogSize bounds the service log: the sink is O_APPEND, so without a
// rotation the file grows for the life of the installation.
const maxLogSize = 16 << 20 // 16 MiB

// setupServiceLogging redirects the process sink to a documented file so the
// SCM-hosted core keeps structured logs without a console. One generation of
// history is kept (kikimora-core.log.old) - enough to diagnose the previous
// run, small enough to never eat the disk.
func setupServiceLogging() (*os.File, error) {
	logDir := filepath.Join(windowsProgramDataRoot, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return nil, fmt.Errorf("create service log directory: %w", err)
	}
	logPath := filepath.Join(logDir, "kikimora-core.log")
	if info, err := os.Stat(logPath); err == nil && info.Size() > maxLogSize {
		_ = os.Rename(logPath, logPath+".old")
	}
	logFile, err := os.OpenFile(logPath,
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return nil, fmt.Errorf("open service log file: %w", err)
	}
	os.Stdout = logFile
	os.Stderr = logFile
	return logFile, nil
}

// serviceCommand implements the install/uninstall/start/stop management verbs.
// Installation pre-creates the ProgramData layout, registers automatic start
// with staged restart recovery and starts the service immediately; fresh
// installs keep every VPN role disabled (no desired state is written).
func serviceCommand(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("service subcommand required: install|uninstall|start|stop")
	}
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect service manager: %w", err)
	}
	defer m.Disconnect()

	switch args[0] {
	case "install":
		exePath, err := os.Executable()
		if err != nil {
			return err
		}
		for _, dir := range []string{
			windowsProgramDataRoot,
			filepath.Join(windowsProgramDataRoot, "state"),
			filepath.Join(windowsProgramDataRoot, "state", "core"),
			filepath.Join(windowsProgramDataRoot, "toads"),
			filepath.Join(windowsProgramDataRoot, "logs"),
			filepath.Join(windowsProgramDataRoot, "leshy", "vpn"),
		} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return fmt.Errorf("create %s: %w", dir, err)
			}
		}
		if err := ensureOwnershipFile(filepath.Join(windowsProgramDataRoot, "ownership.conf")); err != nil {
			return fmt.Errorf("write ownership config: %w", err)
		}
		// R1: the install path also migrates an upgraded legacy layout so a
		// pre-existing managed generation/credential is already authoritative
		// under state\core before the service starts, and a migration error is
		// visible to the installer instead of surfacing as a failed SCM start.
		if err := migrateLegacyWindowsCoreState(windowsProgramDataRoot); err != nil {
			return fmt.Errorf("migrate legacy core state: %w", err)
		}
		service, err := m.CreateService(windowsServiceName, exePath, mgr.Config{
			DisplayName: "Kikimora Core",
			Description: "Kikimora VPN control plane service (supervises Toad processes and the local control IPC)",
			StartType:   mgr.StartAutomatic,
		}, "serve")
		if err != nil {
			return fmt.Errorf("create service: %w", err)
		}
		defer service.Close()
		if err := service.SetRecoveryActions([]mgr.RecoveryAction{
			{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
			{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
			{Type: mgr.ServiceRestart, Delay: 60 * time.Second},
		}, 3600); err != nil {
			return fmt.Errorf("set recovery actions: %w", err)
		}
		if err := service.Start(); err != nil {
			return fmt.Errorf("start service: %w", err)
		}
		return nil
	case "uninstall", "remove":
		service, err := m.OpenService(windowsServiceName)
		if err != nil {
			return fmt.Errorf("open service: %w", err)
		}
		defer service.Close()
		if err := service.Delete(); err != nil {
			return fmt.Errorf("delete service: %w", err)
		}
		return nil
	case "start":
		service, err := m.OpenService(windowsServiceName)
		if err != nil {
			return fmt.Errorf("open service: %w", err)
		}
		defer service.Close()
		return service.Start()
	case "stop":
		service, err := m.OpenService(windowsServiceName)
		if err != nil {
			return fmt.Errorf("open service: %w", err)
		}
		defer service.Close()
		status, err := service.Query()
		if err != nil {
			return fmt.Errorf("query service: %w", err)
		}
		if status.State == svc.Stopped {
			return nil
		}
		_, err = service.Control(svc.Stop)
		return err
	default:
		return fmt.Errorf("unknown service subcommand %q", args[0])
	}
}
