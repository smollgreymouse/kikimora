// Package control implements the local Kikimora control plane. It supervises
// Toad processes; protocol implementations remain owned by kikimora-toad.
package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/core"
	"github.com/smollgreymouse/kikimora/toad/internal/diagnostics"
	"github.com/smollgreymouse/kikimora/toad/internal/endpoint"
	"github.com/smollgreymouse/kikimora/toad/internal/leshy"
	"github.com/smollgreymouse/kikimora/toad/internal/netstate"
	"github.com/smollgreymouse/kikimora/toad/internal/parking"
	"github.com/smollgreymouse/kikimora/toad/internal/platform"
	"github.com/smollgreymouse/kikimora/toad/internal/state"
	"github.com/smollgreymouse/kikimora/toad/internal/supervisor"
	"github.com/smollgreymouse/kikimora/toad/internal/toadctl"
	"github.com/smollgreymouse/kikimora/toad/internal/underlay"
)

const APIVersion = 3

// BuildVersion can be replaced at link time by a release build.
var BuildVersion = "v0.1.0-dev"

type Process interface {
	Wait() error
	Stop() error
}

type Launcher interface {
	Start(context.Context, string) (Process, error)
}

type RoleSnapshot struct {
	ID               string                   `json:"id"`
	Label            string                   `json:"label"`
	Profiles         []string                 `json:"profiles"`
	Protocol         string                   `json:"protocol"`
	State            string                   `json:"state"`
	Reason           string                   `json:"reason,omitempty"`
	RouteReady       bool                     `json:"route_ready"`
	Families         toadctl.RouteFamilies    `json:"families"`
	Interface        state.InterfaceState     `json:"interface"`
	Session          state.SessionState       `json:"session"`
	AvailableActions []string                 `json:"available_actions"`
	DesiredEnabled   bool                     `json:"desired_enabled"`
	Generation       uint64                   `json:"generation,omitempty"`
	PID              int                      `json:"pid,omitempty"`
	Operation        uint64                   `json:"operation"`
	ValidatedEpoch   uint64                   `json:"validated_underlay_epoch"`
	Endpoint         endpoint.State           `json:"endpoint"`
	Publication      leshy.PublicationState   `json:"publication"`
	LeshyIPv6        bool                     `json:"leshy_ipv6"`
	SelectedRoutes   *SelectedRouteStats      `json:"selected_routes,omitempty"`
	Parking          parking.State            `json:"parking"`
	Recovery         core.RecoveryState       `json:"recovery"`
	Validation       toadctl.ValidationResult `json:"validation"`
	// Configured is the non-secret CONFIGURED projection of this role
	// (09G-W5.2): what the operator can edit. The runtime fields above stay the
	// observed truth; the two are deliberately separate.
	Configured ConfiguredRoleSnapshot `json:"configured"`
}

// CompositionTransitionSnapshot is the UI-facing view of an in-flight profile
// switch. It carries no transition id and no token.
type CompositionTransitionSnapshot struct {
	Active bool   `json:"active"`
	Kind   string `json:"kind,omitempty"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
}

type ObserverState struct {
	NetlinkHealthy           bool   `json:"netlink_healthy"`
	UnderlayConvergerHealthy bool   `json:"underlay_converger_healthy"`
	SleepHealthy             bool   `json:"sleep_healthy"`
	NetworkManagerHealthy    bool   `json:"networkmanager_healthy"`
	NetlinkLastError         string `json:"netlink_last_error,omitempty"`
	ConvergerLastError       string `json:"converger_last_error,omitempty"`
	SleepLastError           string `json:"sleep_last_error,omitempty"`
	NetworkManagerLastError  string `json:"networkmanager_last_error,omitempty"`
}

type Snapshot struct {
	Schema          int               `json:"schema"`
	Revision        uint64            `json:"revision"`
	CoreState       string            `json:"core_state"`
	AggregateState  string            `json:"aggregate_state"`
	ActiveProfile   string            `json:"active_profile"`
	Profiles        []string          `json:"profiles"`
	UnderlaySummary string            `json:"underlay_summary"`
	Underlay        netstate.Snapshot `json:"underlay"`
	LeshySupported  bool              `json:"leshy_supported"`
	// ProfileDefaults carries the durable per-profile default preference
	// (09G-W4.3). bypass_mode stays the effective ACTIVE owner.
	ProfileDefaults map[string]string `json:"profile_defaults"`
	// CompositionTransition publishes a non-secret view of an in-flight
	// profile switch (09G-W4.4): the random transition id never reaches the
	// UI, only the phase and the two profile names.
	CompositionTransition CompositionTransitionSnapshot `json:"composition_transition"`
	// RoleConfigUpdate is the technical id of the role whose configuration is
	// being applied right now (09G-W5.7). Empty means no edit is in flight. The
	// UI closes its mutation gates from this field.
	RoleConfigUpdate string         `json:"role_config_update,omitempty"`
	Observers        ObserverState  `json:"observers"`
	Roles            []RoleSnapshot `json:"roles"`
	BackendKind      string         `json:"backend_kind,omitempty"`
	Diagnostics      *Diagnostics   `json:"diagnostics,omitempty"`
	// StartupReady is true only after ServeWithReady bound the control
	// socket (08D1 §31.22). It is false/default in partial startup state
	// and in tests that never serve.
	StartupReady bool `json:"startup_ready"`
	// ModeTransition reports a leshy-mode transaction in flight by its
	// journal phase: none | prepared | config_written | marker_written
	// (08D1 §31.22, D9 §9.2).
	ModeTransition string `json:"mode_transition"`
	// ModeTransitionIDFingerprint is the short hash of the in-flight
	// transition id; it disappears with the journal (D9 §9.2). Never the
	// full id, never a token.
	ModeTransitionIDFingerprint string `json:"mode_transition_id_fingerprint,omitempty"`
	// ManagedMode is true only when the validated marker activated managed
	// selected routing for this process.
	ManagedMode bool `json:"managed_mode"`
	// ModeGeneration is the committed durable generation (0 before the first
	// schema2 transaction).
	ModeGeneration uint64 `json:"mode_generation"`
	// ActivationIDFingerprint is a short hash of the activation id; the full
	// id and the auth token are never exposed.
	ActivationIDFingerprint string `json:"activation_id_fingerprint,omitempty"`
	// RouteAuthorityReady is the §31.11 gate: committed mode recovered,
	// checkpoints restored, writer wired, observer running and the initial
	// stable audit complete.
	RouteAuthorityReady bool `json:"route_authority_ready"`
	// RouteAuthorityError carries the gate error text for diagnostics.
	RouteAuthorityError string `json:"route_authority_error,omitempty"`
}

// managerDependencies holds injectable dependencies for observer goroutines.
// Tests construct the Manager with fakes before goroutines start.
// ManagedRestorePolicy decides when a validated managed marker and its
// checkpoints are applied (Production Plan B1).
//
// Production uses DeferManagedRestore so transition recovery and committed
// generation checks run before any managed role state exists. Tests that do
// not exercise startup ordering keep the immediate behaviour.
type ManagedRestorePolicy int

const (
	// RestoreManagedImmediately applies the marker and restores checkpoints
	// during construction.
	RestoreManagedImmediately ManagedRestorePolicy = iota
	// DeferManagedRestore validates the marker strictly but applies it only
	// through RestoreCommittedManagedState.
	DeferManagedRestore
)

type managerDependencies struct {
	underlayBuilder    func(context.Context) (netstate.Snapshot, error)
	underlayWatch      func(context.Context, chan<- netstate.Invalidation) error
	sleepSource        platform.SleepSource
	interfaceOwnership platform.ManagedInterfaceVerifier
	// configDir overrides the directory derived from the loaded paths. A
	// fresh install has zero of those, and without a directory every
	// CreateTunnel/CreateProfile request fails ("no configuration
	// directory") - the service passes its toads directory explicitly.
	configDir string
	// restorePolicy defaults to RestoreManagedImmediately.
	restorePolicy ManagedRestorePolicy
}

// Diagnostics contains non-secret diagnostic information.
type Diagnostics struct {
	CoreVersion        string                                        `json:"core_version"`
	ProtocolVersion    string                                        `json:"protocol_version"`
	Platform           string                                        `json:"platform"`
	SocketPath         string                                        `json:"socket_path"`
	ManagedInterfaces  map[string]platform.ManagedInterfaceOwnership `json:"managed_interfaces,omitempty"`
	DesiredStateStatus string                                        `json:"desired_state_status,omitempty"`
	Capture            *diagnostics.Status                           `json:"capture,omitempty"`
}

// restartHandoffDeadline bounds how long a role may wait for the replacement toad to
// publish a generation. A replacement that stays alive without coming up must not keep
// the role in Recovering for ever, so the handoff is dropped and recovery re-driven after
// this wait. Atomic because tests shorten it while recovery goroutines from earlier
// tests may still read it.
var restartHandoffDeadline atomic.Int64

func init() { restartHandoffDeadline.Store(int64(90 * time.Second)) }

type Manager struct {
	mu       sync.Mutex
	launcher Launcher
	roles    map[string]*role
	revision uint64
	// policyMu serializes the durable policy transaction: profile
	// registry/membership edits, the desired-state composition and the live
	// Leshy policy mutations (bypass, routing lists, per-role IPv6, generated
	// config rewrites) all share one generated-config/default-route invariant,
	// so they commit one at a time (AUD1, 2026-11-16 post-e7ec9c2 audit §2.4).
	// The lock is never held while waiting for a Toad process to start or stop.
	policyMu sync.Mutex
	// profileSwitchEpoch fences the asynchronous settlement of profile and
	// membership changes: only the settlement created by the newest mutation
	// may start or stop a role process (PROD1, 2026-11-16 audit).
	profileSwitchEpoch uint64
	// bypassMode caches the global default-route decision ("direct" or a role
	// name) so a managed DNS intent never reads the bypass file from disk.
	// SetBypassMode updates it only after the generated config and the Leshy
	// reload succeeded (PROD2, 2026-11-16 audit §3).
	bypassMode       string
	bypassModeLoaded bool
	// bypassTransition fences the in-flight global default-route owner switch
	// (AUD2, 2026-11-16 post-e7ec9c2 audit §3.3): while Active, the old owner
	// is not routable for external bypass intents, so a concurrent Ensure can
	// never re-add the owner the transaction is draining. From/To are
	// diagnostics only and never routable.
	bypassTransition bypassTransition
	// policyAuthorityError is the PC8A §1.9 quarantine overlay: set when a
	// live-policy rollback could not be proven (or a default-route handover
	// recovery is pending), it forces route_authority_ready=false through the
	// snapshot composition, so Desktop safeToMutate fails closed without
	// closing ordinary selected-route reconciliation. It clears only on an
	// explicit proof (ReprovePolicyAuthority) or on a startup that proves the
	// whole chain.
	policyAuthorityError string
	// roleIPv6 caches the committed per-role AAAA policy (PC8A §1.3): strict
	// truth loaded once at startup, updated only by committed live policy
	// mutations. A file modified behind the running core does not silently
	// change runtime truth.
	roleIPv6       map[string]bool
	roleIPv6Loaded bool
	// bypassRecoveryOwners holds the source roles whose restored checkpoints
	// carry pending default-route handover evidence (PC8B §2.4): the
	// recovery driver resumes the handover toward the strict bypass owner
	// and entries are removed as each source completes.
	bypassRecoveryOwners map[string]bool
	// R8B §2.8 startup split: configuredBypassOwner retains the operator's
	// bypass.conf decision while an all-off desired policy keeps the
	// effective runtime bypass mode direct (dormant owner, no bypass.conf
	// rewrite). startupBypassDrainOwner names the dormant owner whose
	// restored synthetic bypass evidence still needs the pre-reconciler
	// drain (CompleteStartupBypassDrain); empty means nothing to drain.
	// startupCommitted keeps the post-recovery committed descriptor so the
	// drain's config re-render can re-verify the exact marker identity.
	configuredBypassOwner   string
	startupBypassDrainOwner string
	startupCommitted        committedManagedState
	activeProfile           string
	profileToRoles          map[string][]string
	// Profiles registered without roles. A profile is an explicit set of roles, so an
	// empty profile only exists through this list; it is seeded into profileToRoles
	// whenever the map is rebuilt.
	declaredProfiles      []string
	socketPath            string
	changed               chan struct{}
	underlay              netstate.Snapshot
	product               *core.Controller
	autoRecovery          bool
	backoffs              map[string]*supervisor.Backoff
	recoveryBackoffs      map[string]*supervisor.Backoff
	failureStreak         map[string]int
	recoveryRetryPending  map[string]bool
	recoveryCancels       map[string]context.CancelFunc
	startBackoffs         map[string]*supervisor.Backoff
	startRetryPending     map[string]bool
	restartHandoffPending map[string]bool

	// configDir is where the loaded toad configurations live; CreateTunnel and
	// CreateProfile write new files next to them.
	configDir string

	// routingDir overrides where the Leshy routing lists live; empty means the default.
	routingDir string
	// leshyConfigPath overrides the generated router configuration; empty means the default.
	leshyConfigPath string
	// bypassConfigPath overrides the global bypass decision file; empty means the default.
	bypassConfigPath string
	// leshyPublicationDir overrides the generated zone publication root; empty
	// means config.DefaultLeshyVPNDir(). The same root must reach the
	// leshy.FileBridge (runServe passes opts.leshyPublicationDir to both).
	leshyPublicationDir string
	// roleStateRoot overrides the mutable per-role state root (09G-W3.1);
	// empty means the platform default (Linux /var/lib/kikimora/toads).
	roleStateRoot string
	// secretsDir overrides the core-owned per-role secret directory
	// (09G-W3.1); empty means the platform default
	// (Linux /etc/kikimora/secrets).
	secretsDir string
	// profileDefaults is the durable per-profile default-route preference
	// (09G-W4.1): profile -> direct | role. The EFFECTIVE active owner stays
	// in bypass.conf; this map is profile metadata loaded once and updated
	// through the policy transactions.
	profileDefaults map[string]string
	// compositionTransition is the live switch token (09G-W4.4). While it is
	// Active, every other policy transaction is rejected instead of
	// interleaving with the staged target role.
	compositionTransition compositionTransition
	// roleConfigUpdate is the single in-flight connected-role configuration
	// replacement (09G-W5.7); roleConfigUpdateSeq issues its token.
	roleConfigUpdateSeq uint64
	roleConfigUpdate    roleConfigUpdateState
	// profileSwitchDeadline overrides the target-readiness window of a profile
	// switch; zero means profileSwitchReadinessDeadline (tests only).
	profileSwitchDeadline time.Duration
	// runtimePathsClosed freezes the path overrides once StartupManagedAuthority
	// begins: transition recovery reads the generated config from them.
	runtimePathsClosed bool
	// reloadHook overrides the Leshy restart for tests; empty means the real one.
	reloadHook            func(context.Context) error
	monitorCancel         context.CancelFunc
	recoveryDriver        core.RecoveryDriver
	interfaceOwnership    platform.ManagedInterfaceVerifier
	managedOwnership      map[string]platform.ManagedInterfaceOwnership
	networkManagerBlocked map[string]bool
	desiredStore          DesiredStateStore
	desiredStateStatus    string
	diagnostics           *diagnostics.Collector
	shuttingDown          bool
	underlayInvalidations chan netstate.Invalidation
	underlayBuilder       func(context.Context) (netstate.Snapshot, error)
	underlayWatchFn       func(context.Context, chan<- netstate.Invalidation) error
	sleepSource           platform.SleepSource
	observers             ObserverState
	suspended             bool
	selectedRoutes        *SelectedRouteManager
	// managedSelectedRoles gates the managed recovery sequence per role;
	// the config generation (08D K8) flips it when a role's generated Leshy
	// configuration uses routing_backend = "kikimora".
	managedSelectedRoles map[string]bool
	// managedSocket is the activated control socket; empty means the install
	// is in legacy-file mode.
	managedSocket string

	// startupReady flips exactly once when ServeWithReady has bound and
	// protected the control socket (08D1 §31.22). Packaged dependents poll
	// the snapshot for it; a partial startup never reports ready.
	startupReady bool
	// Managed-mode diagnostics (Production Plan B4): the committed mode
	// generation and the activation fingerprint only. The auth token and the
	// full ActivationID never leave the process.
	modeGeneration          uint64
	activationIDFingerprint string
	// stateDir is the hardened core state directory that holds the mode
	// journal, the committed-generation counter and the privileged auth key.
	// The privileged mode transaction owns it (08D1 plan D5-D7).
	stateDir string
	// writerLockPath overrides the shared Leshy writer lock file in tests.
	writerLockPath         string
	modeTransitionInFlight bool
	// modeTransitionPhase/modeTransitionIDFingerprint describe the live
	// fail-closed gate (D7R §7.1/D9 §9.2): the journal phase and a short
	// hash of the transition id. Never the full id, never a token.
	modeTransitionPhase         string
	modeTransitionIDFingerprint string
	// managedActivationID is the activation recorded by the applied marker. It
	// is written into every generated managed configuration together with the
	// committed generation (plan D2/D5).
	managedActivationID string

	// privilegedAuth is the service-to-service bearer credential for
	// privileged control methods (08D1 §31.6); nil means the install runs
	// without a key (development) and every privileged call takes the legacy
	// peer-policy branch.
	privilegedAuth []byte
	// legacyAuthRequests counts privileged calls served through the temporary
	// unauthenticated v1 branch (§31.6): observable, isolated, removable at
	// Stage 10.
	legacyAuthRequests uint64
}

type role struct {
	configPath             string
	cfg                    *config.Config
	process                Process
	lastError              string
	enabled                bool // desired state: true = should be running
	observed               state.Snapshot
	stateValid             bool
	streamed               bool
	controlSocket          string
	operation              uint64
	validationInFlight     bool
	recoveryInFlight       bool
	validationPendingEpoch uint64
	startPending           bool
	startReason            string
	// startInFlight marks a launcher.Start call that has not assigned
	// r.process yet, so a concurrent settlement or retry never double-starts
	// the same role.
	startInFlight  bool
	everRouteReady bool
	// removalPending fences the role during RemoveTunnel (R8A §1.7): the
	// TOML is being removed and the role must not be re-enabled or made
	// the default route during that window.
	removalPending bool
	// profileWarmupID/profileWarmupReady mark the target default role staged
	// by an in-flight profile switch (09G-W4.4). The warmup exists only while
	// compositionTransition is active: the process may run and validate, but
	// its ordinary Leshy zone is never published until promotion. The state is
	// never written to desired.json, so a crash falls back to the durable
	// profile/desired state through the switch journal.
	profileWarmupID    string
	profileWarmupReady bool
}

// compositionTransition is the in-memory token of one in-flight profile
// switch (09G-W4.4). It is what lets SetActiveProfile release policyMu while
// waiting for a target Toad without admitting another policy transaction: every
// profile/membership/default/role-config mutation checks Active under m.mu and
// rejects. ID never reaches the UI snapshot; From/To are diagnostics.
type compositionTransition struct {
	Active     bool
	Kind       string // "profile-switch"
	ID         string
	From       string
	To         string
	StagedRole string
}

// bypassTransition describes one in-flight global default-route owner switch
// (AUD2 §3.3). While Active, the selected-route resolver denies every
// external bypass intent: neither From nor To is routable until the switch
// commits or rolls back.
type bypassTransition struct {
	Active bool
	From   string
	To     string
}

// configDirectory returns the directory the loaded configurations share, which is where
// new toad files are written.
func configDirectory(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	return filepath.Dir(paths[0])
}

func NewManager(paths []string, launcher Launcher, socketPath string) (*Manager, error) {
	return newManager(paths, launcher, socketPath, "", "")
}

// NewManagerWithLegacy enables the compatibility reader for the original
// /etc/kikimora/leshy/vpn.conf and its endpoint-provider scripts.
func NewManagerWithLegacy(paths []string, launcher Launcher, socketPath, legacyPath, providerDir string) (*Manager, error) {
	return NewManagerWithConfigDir("", paths, launcher, socketPath, legacyPath, providerDir)
}

// NewManagerWithConfigDir is NewManagerWithLegacy with an explicit configuration
// directory: a fresh install loads zero TOMLs, and without this override the
// core would reject every CreateTunnel/CreateProfile request.
func NewManagerWithConfigDir(configDir string, paths []string, launcher Launcher, socketPath, legacyPath, providerDir string) (*Manager, error) {
	// Production constructs the manager with deferred managed restore: the
	// committed mode is applied only after transition recovery and the
	// committed-generation check (Production Plan B1/B2).
	return NewManagerWithLegacyAndDeps(configDir, paths, launcher, socketPath, legacyPath, providerDir, managerDependencies{
		restorePolicy: DeferManagedRestore,
	})
}

func newManager(paths []string, launcher Launcher, socketPath, legacyPath, providerDir string) (*Manager, error) {
	return newManagerWithDeps(paths, launcher, socketPath, legacyPath, providerDir, managerDependencies{
		underlayBuilder:    nil, // filled below
		underlayWatch:      nil, // filled below
		sleepSource:        nil, // filled below
		interfaceOwnership: nil, // filled below
	})
}

func NewManagerWithLegacyAndDeps(configDir string, paths []string, launcher Launcher, socketPath, legacyPath, providerDir string, deps managerDependencies) (*Manager, error) {
	deps.configDir = configDir
	return newManagerWithDeps(paths, launcher, socketPath, legacyPath, providerDir, deps)
}

func newManagerWithDeps(paths []string, launcher Launcher, socketPath, legacyPath, providerDir string, deps managerDependencies) (*Manager, error) {
	if launcher == nil {
		return nil, errors.New("control launcher is nil")
	}
	m := &Manager{
		launcher:              launcher,
		roles:                 make(map[string]*role),
		revision:              1,
		activeProfile:         "default",
		profileToRoles:        make(map[string][]string),
		socketPath:            socketPath,
		changed:               make(chan struct{}),
		underlayInvalidations: make(chan netstate.Invalidation, 64),
		backoffs:              make(map[string]*supervisor.Backoff),
		configDir:             configDirectory(paths),
		recoveryBackoffs:      make(map[string]*supervisor.Backoff),
		recoveryRetryPending:  make(map[string]bool),
		recoveryCancels:       make(map[string]context.CancelFunc),
		startBackoffs:         make(map[string]*supervisor.Backoff),
		startRetryPending:     make(map[string]bool),
		restartHandoffPending: make(map[string]bool),
		managedOwnership:      make(map[string]platform.ManagedInterfaceOwnership),
		managedSelectedRoles:  make(map[string]bool),
		networkManagerBlocked: make(map[string]bool),
	}
	if deps.configDir != "" {
		m.configDir = deps.configDir
	}
	if deps.underlayBuilder != nil {
		m.underlayBuilder = deps.underlayBuilder
	} else {
		m.underlayBuilder = m.buildUnderlaySnapshot
	}
	if deps.underlayWatch != nil {
		m.underlayWatchFn = deps.underlayWatch
	} else {
		m.underlayWatchFn = underlay.DefaultWatch
	}
	if deps.sleepSource != nil {
		m.sleepSource = deps.sleepSource
	} else {
		m.sleepSource = platform.DefaultSleepSource()
	}
	if deps.interfaceOwnership != nil {
		m.interfaceOwnership = deps.interfaceOwnership
	} else {
		m.interfaceOwnership = platform.DefaultManagedInterfaceVerifier()
	}
	configs := make([]*config.Config, 0, len(paths))
	for _, path := range paths {
		cfg, err := config.LoadWithLegacy(path, legacyPath, providerDir)
		if err != nil {
			return nil, fmt.Errorf("load Toad config %q: %w", path, err)
		}
		if _, exists := m.roles[cfg.Name]; exists {
			return nil, fmt.Errorf("duplicate Toad name %q", cfg.Name)
		}
		m.roles[cfg.Name] = &role{configPath: path, cfg: cfg}
		configs = append(configs, cfg)
	}
	// Teardown isolates roles by rule priority and Leshy zone; a conflicting
	// set makes a disconnect able to remove a sibling's resources. Existing
	// installs can carry such duplicates (the lab VM's awg and xray-nl share
	// priority 50), so refuse nothing at boot: warn loudly instead, the
	// operator migrates the configs at their own pace.
	if err := config.ValidateEndpointPolicies(configs); err != nil {
		fmt.Fprintf(os.Stderr, "kikimora-core: endpoint policy set: %v\n", err)
	}
	// Zero managed Toads is a valid fail-closed state: a fresh installation
	// starts with no roles, serves snapshots and accepts desired-state edits,
	// then activates each role once its TOML is staged.
	names := m.namesLocked()
	if m.configDir != "" {
		declared, err := config.ReadDeclaredProfiles(m.configDir)
		if err != nil {
			return nil, err
		}
		m.declaredProfiles = declared
	}
	m.rebuildProfileMapLocked()
	// 09G-W4.1: load the durable per-profile default preference and validate
	// every entry against the loaded composition: the referenced profile
	// exists, a non-direct role exists and belongs to that profile.
	if m.configDir != "" {
		defaults, defaultsErr := config.ReadProfileDefaults(m.configDir)
		if defaultsErr != nil {
			return nil, fmt.Errorf("load profile defaults: %w", defaultsErr)
		}
		for profile, mode := range defaults.Profiles {
			if _, profileKnown := m.profileToRoles[profile]; !profileKnown && profile != "default" {
				return nil, fmt.Errorf("profile default %q references unknown profile %q", mode, profile)
			}
			if mode == config.BypassDirect {
				continue
			}
			roleKnown := false
			if _, ok := m.roles[mode]; ok {
				roleKnown = slices.Contains(m.roles[mode].cfg.Profiles, profile) ||
					profile == "default"
			}
			if !roleKnown {
				return nil, fmt.Errorf("profile default %q references role %q outside profile %q",
					mode, mode, profile)
			}
		}
		m.profileDefaults = defaults.Profiles
	} else {
		m.profileDefaults = map[string]string{}
	}
	specs := make([]core.RoleSpec, 0, len(names))
	for _, name := range names {
		r := m.roles[name]
		specs = append(specs, core.RoleSpec{ID: name, Protocol: string(r.cfg.Protocol), Interface: r.cfg.Interface, LeshyZone: r.cfg.EffectiveEndpointPolicy().Zone})
	}
	m.product = core.NewController(specs)
	m.selectedRoutes = m.newSelectedRouteManager(specs)
	// Strict managed-mode restore (08D1 §2.3/§2.4): a malformed marker or a
	// corrupt checkpoint fails core startup instead of silently falling
	// back to local mode.
	//
	// D7R (packet §5.1): the production deferred constructor reads nothing.
	// The committed state is loaded fresh from disk only after transition
	// recovery (StartupManagedAuthority); a marker snapshot cached here would
	// go stale across a roll-forward, which creates or removes the marker
	// after this point (P0-1).
	if deps.restorePolicy != DeferManagedRestore {
		marker, markerExists, err := m.readManagedMarkerFile()
		if err != nil {
			return nil, err
		}
		if markerExists {
			m.applyManagedMarker(marker)
			if err := m.restoreManagedCheckpoints(marker); err != nil {
				return nil, err
			}
		}
	}
	monitorCtx, cancel := context.WithCancel(context.Background())
	m.monitorCancel = cancel
	go m.watchUnderlay(monitorCtx)
	go m.product.Run(monitorCtx)
	go m.watchSleep(monitorCtx)
	go m.watchManagedInterfaceOwnership(monitorCtx)
	return m, nil
}

func (m *Manager) SetDesiredStateStore(store DesiredStateStore) {
	m.mu.Lock()
	m.desiredStore = store
	m.mu.Unlock()
}

func (m *Manager) SetDesiredStateStatus(status string) {
	m.mu.Lock()
	if m.desiredStateStatus != status {
		m.desiredStateStatus = status
		m.bumpLocked()
	}
	m.mu.Unlock()
}

func (m *Manager) desiredStateLocked() PersistedDesiredState {
	roles := make(map[string]bool, len(m.roles))
	for name, r := range m.roles {
		roles[name] = r.enabled
	}
	return PersistedDesiredState{
		Schema:        DesiredStateSchema,
		ActiveProfile: m.activeProfile,
		Roles:         roles,
	}
}

func (m *Manager) persistDesiredLocked(ctx context.Context) error {
	if m.desiredStore == nil {
		return nil
	}
	if err := m.desiredStore.Save(ctx, m.desiredStateLocked()); err != nil {
		m.desiredStateStatus = "save failed: " + err.Error()
		return err
	}
	m.desiredStateStatus = "persisted"
	return nil
}

// RestoreDesiredState applies persisted operator intent without rewriting the
// store. Process startup uses the same ordinary role launcher as live commands.
func (m *Manager) RestoreDesiredState(ctx context.Context, desired PersistedDesiredState) error {
	// A role that cannot authenticate must not stop the core from starting: collect the
	// reasons from the on-disk configs before taking the manager lock.
	blocked := make(map[string]error)
	m.mu.Lock()
	paths := make(map[string]string, len(m.roles))
	for name, r := range m.roles {
		paths[name] = r.configPath
	}
	m.mu.Unlock()
	for name, path := range paths {
		if err := credentialErrorFor(nil, path); err != nil {
			blocked[name] = err
		}
	}
	m.mu.Lock()
	for _, name := range m.namesLocked() {
		m.mu.Unlock()
		if err := m.roleCredentialError(name); err != nil {
			blocked[name] = err
		}
		m.mu.Lock()
	}
	m.mu.Unlock()

	m.mu.Lock()
	profile := desired.ActiveProfile
	if profile == "" {
		profile = "default"
	}
	if _, ok := m.profileToRoles[profile]; !ok {
		// A profile disappears when its role configs are edited or removed while the
		// persisted desired state still names it. Refusing to start turned that into
		// a crash loop that only file surgery could break, so fall back to the
		// default profile, keep the per-role flags and say so loudly.
		if _, fallback := m.profileToRoles["default"]; !fallback {
			m.mu.Unlock()
			return fmt.Errorf("persisted active profile %q is not configured and no default profile exists", profile)
		}
		fmt.Fprintf(os.Stderr, "kikimora-core: persisted active profile %q is not configured; falling back to \"default\"\n", profile)
		m.desiredStateStatus = fmt.Sprintf("restored with fallback from profile %q", profile)
		profile = "default"
	}
	m.activeProfile = profile
	names := m.namesLocked()
	start := make([]string, 0, len(names))
	for _, name := range names {
		r := m.roles[name]
		enabled := desired.Roles[name]
		if enabled {
			if err, bad := blocked[name]; bad {
				r.enabled = false
				r.lastError = err.Error()
				m.roles[name] = r
				_ = m.product.SetRoleDesired(ctx, name, false)
				fmt.Fprintf(os.Stderr, "kikimora-core: role %q disabled: %v\n", name, err)
				continue
			}
		}
		r.enabled = enabled
		_ = m.product.SetRoleDesired(ctx, name, enabled)
		if enabled {
			start = append(start, name)
		}
	}
	m.desiredStateStatus = "restored"
	m.bumpLocked()
	m.mu.Unlock()

	var errs []error
	for _, name := range start {
		if err := m.startRoleProcess(ctx, name); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// ConnectAll enables and starts every role in the active profile. Roles not
// in the active profile are disabled: the profile is the operator's intent
// for which tunnels should be up. Without this guard, a ConnectAll after a
// profile switch would re-enable roles from other profiles.
//
// 09G-W3.6: the desired-state mutation serializes on policyMu like every
// other composition intent (create/remove/profile/membership/default). The
// lock is released immediately after the durable desired commit, before any
// Toad process starts — policyMu is never held while a process starts.
func (m *Manager) ConnectAll(ctx context.Context) error {
	m.policyMu.Lock()
	// 09G-W4.4/W5.7: an aggregate connect is a policy transaction like any
	// other and is refused while a switch or a role edit owns the composition.
	if err := m.rejectSwitchLocked("connecting every role"); err != nil {
		m.policyMu.Unlock()
		return err
	}
	if err := m.rejectConfigUpdateLocked("connecting every role"); err != nil {
		m.policyMu.Unlock()
		return err
	}
	m.mu.Lock()
	names := m.namesLocked()
	previous := make(map[string]bool, len(names))
	for _, name := range names {
		r := m.roles[name]
		previous[name] = r.enabled
		// The active profile determines which roles should be enabled.
		want := m.activeProfile == "default"
		for _, p := range r.cfg.Profiles {
			if p == m.activeProfile {
				want = true
				break
			}
		}
		if r.enabled != want {
			r.operation++
		}
		r.enabled = want
		_ = m.product.SetRoleDesired(ctx, name, want)
	}
	if err := m.persistDesiredLocked(ctx); err != nil {
		for _, name := range names {
			r := m.roles[name]
			if r.enabled != previous[name] {
				r.operation--
			}
			r.enabled = previous[name]
			_ = m.product.SetRoleDesired(ctx, name, previous[name])
		}
		m.mu.Unlock()
		m.policyMu.Unlock()
		return fmt.Errorf("persist desired state: %w", err)
	}
	m.bumpLocked()
	m.mu.Unlock()
	m.policyMu.Unlock()

	var errs []error
	for _, name := range names {
		if err := m.startRoleProcess(ctx, name); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// DisconnectAll disables and stops every configured role.
//
// 09G-W3.6: the desired-state mutation serializes on policyMu like every
// other composition intent. The lock is released immediately after the
// durable desired commit, before any Toad process stops or releases
// resources — policyMu is never held while a process stops.
func (m *Manager) DisconnectAll() error {
	ctx := context.Background()
	m.policyMu.Lock()
	if err := m.rejectSwitchLocked("disconnecting every role"); err != nil {
		m.policyMu.Unlock()
		return err
	}
	if err := m.rejectConfigUpdateLocked("disconnecting every role"); err != nil {
		m.policyMu.Unlock()
		return err
	}
	m.mu.Lock()
	names := m.namesLocked()
	previous := make(map[string]bool, len(names))
	for _, name := range names {
		r := m.roles[name]
		previous[name] = r.enabled
		if r.enabled {
			r.operation++
		}
		r.enabled = false
		_ = m.product.SetRoleDesired(ctx, name, false)
		// See DisconnectRole: mid-recovery product state must not survive a
		// disconnect, or the aggregate stays Connecting over Stopped roles.
		_ = m.product.SetRecovery(name, core.RecoveryState{}, core.RoleStopped, "disconnected")
		_ = m.product.SetRetrySchedule(name, time.Time{})
	}
	if err := m.persistDesiredLocked(ctx); err != nil {
		for _, name := range names {
			r := m.roles[name]
			if r.enabled != previous[name] {
				r.operation--
			}
			r.enabled = previous[name]
			_ = m.product.SetRoleDesired(ctx, name, previous[name])
		}
		m.mu.Unlock()
		m.policyMu.Unlock()
		return fmt.Errorf("persist desired state: %w", err)
	}
	m.bumpLocked()
	m.mu.Unlock()
	m.policyMu.Unlock()

	var errs []error
	for _, name := range names {
		// Every role is disabled either way, so a failed stop must not skip
		// the release: the last successful release also drops the table-51890
		// sentinels and DisconnectAll must leave zero owned resources behind.
		stopErr := m.stopRoleProcess(name)
		releaseErr := m.releaseRoleResources(ctx, name, true)
		if err := errors.Join(stopErr, releaseErr); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// ConnectRole enables the role and starts its process if not already running.
func (m *Manager) ConnectRole(ctx context.Context, name string) error {
	// Checked before taking the lock: roleCredentialError takes it itself.
	if err := m.roleCredentialError(name); err != nil {
		m.failByConfiguration(name, err)
		return err
	}
	// R8B 2.10: the desired-state commit shares the policy transaction with
	// the profile/bypass mutations — one serialized composition truth.
	m.policyMu.Lock()
	// 09G-W4.4/W5.7: neither an in-flight profile switch nor a connected-role
	// configuration replacement admits a new connect — both would have to reason
	// about a second intent for the same composition.
	if err := m.rejectSwitchLocked("connecting a role"); err != nil {
		m.policyMu.Unlock()
		return err
	}
	if err := m.rejectConfigUpdateLocked("connecting a role"); err != nil {
		m.policyMu.Unlock()
		return err
	}
	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok {
		m.mu.Unlock()
		m.policyMu.Unlock()
		return fmt.Errorf("unknown Toad %q", name)
	}
	// R8B 2.9: manual per-role connect is an override only INSIDE the active
	// profile. A desired=true outside the active profile would create
	// persisted state the next startup validation rejects.
	if r.removalPending {
		m.mu.Unlock()
		m.policyMu.Unlock()
		return fmt.Errorf("role %q is pending removal; it cannot be re-enabled", name)
	}
	// R8B 2.9: manual per-role connect is an override only INSIDE the active
	// profile. A desired=true outside the active profile would create
	// persisted state the next startup validation rejects.
	if !slices.Contains(m.profileToRoles[m.activeProfile], name) {
		active := m.activeProfile
		m.mu.Unlock()
		m.policyMu.Unlock()
		return fmt.Errorf("role %q is not part of the active profile %q; switch profiles or add the role first", name, active)
	}
	wasEnabled, oldOperation := r.enabled, r.operation
	if !r.enabled {
		r.operation++
	}
	r.enabled = true
	_ = m.product.SetRoleDesired(ctx, name, true)
	if err := m.persistDesiredLocked(ctx); err != nil {
		r.enabled = wasEnabled
		r.operation = oldOperation
		_ = m.product.SetRoleDesired(ctx, name, wasEnabled)
		m.mu.Unlock()
		m.policyMu.Unlock()
		return fmt.Errorf("persist desired state: %w", err)
	}
	m.bumpLocked()
	m.mu.Unlock()
	m.policyMu.Unlock()
	return m.startRoleProcess(ctx, name)
}

func isTransientStartPrerequisite(err error) bool {
	return errors.Is(err, core.ErrUnderlayPathUnavailable) ||
		errors.Is(err, core.ErrEndpointResolutionPending)
}

func (m *Manager) prepareRoleStart(ctx context.Context, name string) (bool, error) {
	m.mu.Lock()
	r, ok := m.roles[name]
	driver := m.recoveryDriver
	autoRecovery := m.autoRecovery
	if !ok {
		m.mu.Unlock()
		return false, fmt.Errorf("unknown Toad %q", name)
	}
	if !r.enabled || r.process != nil {
		m.mu.Unlock()
		return false, nil
	}
	m.mu.Unlock()

	if !autoRecovery || driver == nil {
		return true, nil
	}
	if err := driver.ApplyEndpoint(ctx, name); err != nil {
		if !isTransientStartPrerequisite(err) {
			return false, fmt.Errorf("prepare endpoint policy for Toad %q: %w", name, err)
		}
		reason := "waiting for endpoint route before transport start: " + err.Error()
		m.mu.Lock()
		if current, exists := m.roles[name]; exists && current.enabled && current.process == nil {
			current.startPending = true
			current.startReason = reason
			current.lastError = ""
			m.bumpLocked()
		}
		m.mu.Unlock()
		m.product.MarkRecovering(name, reason)
		m.scheduleStartRetry(name)
		return false, nil
	}

	m.mu.Lock()
	if current, exists := m.roles[name]; exists {
		current.startPending = false
		current.startReason = ""
		delete(m.startBackoffs, name)
		delete(m.startRetryPending, name)
		m.bumpLocked()
	}
	m.mu.Unlock()
	return true, nil
}

func (m *Manager) scheduleStartRetry(name string) {
	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok || !r.enabled || r.process != nil || !r.startPending || m.startRetryPending[name] {
		m.mu.Unlock()
		return
	}
	backoff := m.startBackoffs[name]
	if backoff == nil {
		backoff = &supervisor.Backoff{}
		m.startBackoffs[name] = backoff
	}
	delay := backoff.Next()
	m.startRetryPending[name] = true
	m.product.SetRetrySchedule(name, time.Now().Add(delay))
	m.mu.Unlock()

	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		<-timer.C

		m.mu.Lock()
		m.startRetryPending[name] = false
		r, ok := m.roles[name]
		eligible := ok && r.enabled && r.process == nil && r.startPending
		m.mu.Unlock()
		m.product.SetRetrySchedule(name, time.Time{})
		if eligible {
			_ = m.startRoleProcess(context.Background(), name)
		}
	}()
}

func (m *Manager) retryPendingStarts() {
	m.mu.Lock()
	names := make([]string, 0, len(m.roles))
	for name, r := range m.roles {
		if r.enabled && r.process == nil && r.startPending {
			names = append(names, name)
		}
	}
	m.mu.Unlock()
	for _, name := range names {
		_ = m.startRoleProcess(context.Background(), name)
	}
}

func (m *Manager) startRoleProcess(ctx context.Context, name string) error {
	// A role that cannot authenticate must fail here with a reason, not sit in
	// Recovering while OpenConnect retries without credentials for ever.
	if err := m.roleCredentialError(name); err != nil {
		m.failByConfiguration(name, err)
		return err
	}
	ready, err := m.prepareRoleStart(ctx, name)
	if err != nil || !ready {
		return err
	}

	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("unknown Toad %q", name)
	}
	if !r.enabled || r.process != nil || r.startInFlight {
		m.mu.Unlock()
		return nil
	}
	_ = m.product.BeginToadGeneration(name)
	path := r.configPath
	statePath := filepath.Join(r.cfg.StateDir, "state.json")
	r.stateValid = false
	r.validationPendingEpoch = 0
	r.startPending = false
	r.startReason = ""
	r.startInFlight = true
	delete(m.restartHandoffPending, name)
	m.mu.Unlock()
	_ = os.Remove(statePath)

	p, err := m.launcher.Start(ctx, path)
	if err != nil {
		m.mu.Lock()
		if current, exists := m.roles[name]; exists {
			current.startInFlight = false
			current.lastError = err.Error()
			m.bumpLocked()
		}
		m.mu.Unlock()
		return fmt.Errorf("start Toad %q: %w", name, err)
	}

	m.mu.Lock()
	r = m.roles[name]
	if r == nil {
		m.mu.Unlock()
		_ = p.Stop()
		return nil
	}
	r.startInFlight = false
	if r.process != nil || !r.enabled {
		m.mu.Unlock()
		_ = p.Stop()
		return nil
	}
	r.process = p
	r.controlSocket = filepath.Join(r.cfg.StateDir, "control.sock")
	r.lastError = ""
	m.bumpLocked()
	socket := r.controlSocket
	m.mu.Unlock()
	m.product.SetRetrySchedule(name, time.Time{})
	go m.wait(name, p)
	go m.subscribeToad(name, p, socket)
	return nil
}

// DisconnectRole disables the role and stops its process.
func (m *Manager) DisconnectRole(name string) error {
	ctx := context.Background()
	// R8B 2.10: the desired-state commit shares the policy transaction.
	m.policyMu.Lock()
	if err := m.rejectSwitchLocked("disconnecting a role"); err != nil {
		m.policyMu.Unlock()
		return err
	}
	if err := m.rejectConfigUpdateLocked("disconnecting a role"); err != nil {
		m.policyMu.Unlock()
		return err
	}
	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok {
		m.mu.Unlock()
		m.policyMu.Unlock()
		return fmt.Errorf("unknown Toad %q", name)
	}
	// R8B 2.6: disconnecting the live global default-route owner would
	// remove already-selected catch-all protection while the durable policy
	// still names that role. Fail closed — the operator moves the default
	// route first (direct or another Ready role via the protected handover).
	if owner, hasOwner := m.bypassOwnerLocked(); hasOwner && owner == name {
		m.mu.Unlock()
		m.policyMu.Unlock()
		return fmt.Errorf(
			"role %q owns the global default route; set the default route to %q or another Ready role first",
			name, config.BypassDirect)
	}
	wasEnabled, oldOperation := r.enabled, r.operation
	if r.enabled {
		r.operation++
	}
	r.enabled = false
	r.startPending = false
	r.startReason = ""
	delete(m.startRetryPending, name)
	delete(m.startBackoffs, name)
	_ = m.product.SetRoleDesired(ctx, name, false)
	// A role interrupted mid-recovery (restart handoff, failed start) keeps the
	// product-side Recovering/Starting state, which the aggregate reads as
	// active: the UI would show Connecting for ever over a Stopped role. The
	// explicit disconnect is final, so the product state goes to Stopped.
	_ = m.product.SetRecovery(name, core.RecoveryState{}, core.RoleStopped, "disconnected")
	_ = m.product.SetRetrySchedule(name, time.Time{})
	if err := m.persistDesiredLocked(ctx); err != nil {
		r.enabled = wasEnabled
		r.operation = oldOperation
		_ = m.product.SetRoleDesired(ctx, name, wasEnabled)
		m.mu.Unlock()
		m.policyMu.Unlock()
		return fmt.Errorf("persist desired state: %w", err)
	}
	r.lastError = ""
	m.bumpLocked()
	m.mu.Unlock()
	// R8B 2.10: the policyMu covers only validation + desired commit; the
	// long process stop/release runs without it.
	m.policyMu.Unlock()
	stopErr := m.stopRoleProcess(name)
	// The role is disabled either way, so a failed stop must not skip the
	// release: the owned resources would silently outlive the disconnect.
	releaseErr := m.releaseRoleResources(ctx, name, true)
	return errors.Join(stopErr, releaseErr)
}

// releaseRoleResources runs the explicit-disconnect teardown after the role
// process stopped: publication, endpoint policy (and the table sentinels when
// this role was the last owner), parks and the ownership checkpoint. A
// successful disconnect must never be reported from incomplete cleanup, so the
// residue is recorded on the role and returned to the caller. With
// skipIfEnabled, a role re-enabled concurrently between the stop and this
// release is left alone; the graceful-stop release passes false, because there
// it is exactly the still-desired roles whose resources must go.
func (m *Manager) releaseRoleResources(ctx context.Context, name string, skipIfEnabled bool) error {
	m.mu.Lock()
	driver := m.recoveryDriver
	r, ok := m.roles[name]
	reEnabled := ok && r != nil && r.enabled
	m.mu.Unlock()
	if driver == nil || (skipIfEnabled && reEnabled) {
		return nil
	}
	// Kernel and filesystem mutations need a bound: a hung netlink call must
	// not block DisconnectRole and, through it, the whole DisconnectAll loop.
	releaseCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := driver.ReleaseResources(releaseCtx, name); err != nil {
		m.mu.Lock()
		if r, ok := m.roles[name]; ok {
			r.lastError = fmt.Sprintf("cleanup incomplete: %v", err)
			m.bumpLocked()
		}
		m.mu.Unlock()
		return err
	}
	m.mu.Lock()
	if r, ok := m.roles[name]; ok && r.lastError != "" {
		r.lastError = ""
		m.bumpLocked()
	}
	m.mu.Unlock()
	return nil
}

func (m *Manager) stopRoleProcess(name string) error {
	return m.stopRoleProcessFenced(name, nil)
}

// stopRoleProcessFenced performs the process teardown under one lock hold. The
// optional allowed predicate runs while m.mu is held, so a profile settlement
// cannot observe a current epoch and then stop a role that a newer intent has
// just re-enabled.
func (m *Manager) stopRoleProcessFenced(name string, allowed func(*role) bool) error {
	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("unknown Toad %q", name)
	}
	if allowed != nil && !allowed(r) {
		m.mu.Unlock()
		return errStaleProfileSettlement
	}
	p := r.process
	controlSocket := r.controlSocket
	r.process = nil
	r.validationPendingEpoch = 0
	delete(m.restartHandoffPending, name)
	// An explicit stop cancels an in-flight recovery worker and its armed
	// retry: the UI reads a disconnect during recovery as "stop trying now",
	// not "keep mutating routes in the background".
	if cancelRecovery := m.recoveryCancels[name]; cancelRecovery != nil {
		delete(m.recoveryCancels, name)
		cancelRecovery()
	}
	delete(m.recoveryRetryPending, name)
	delete(m.recoveryBackoffs, name)
	delete(m.failureStreak, name)
	m.bumpLocked()
	m.mu.Unlock()
	if p != nil {
		m.stopToad(controlSocket)
		if err := p.Stop(); err != nil {
			return fmt.Errorf("stop Toad %q: %w", name, err)
		}
	}
	return nil
}

// RetryRole attempts to restart a failed or deferred enabled role. A Recovering role
// with a live process is not restarted here (the supervisor owns the transport), but
// the operator's retry must still do something: the recovery pipeline is kicked at
// once instead of waiting for the next underlay epoch that may never come.
func (m *Manager) RetryRole(ctx context.Context, name string) error {
	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("unknown Toad %q", name)
	}
	// §37.10: an integrity-quarantined role is processed here FIRST — the
	// full exact snapshot decides between keeping the quarantine (zero
	// destructive mutation) and requesting the managed recovery. The
	// generic process restart must not run first.
	m.mu.Unlock()
	if m.selectedRoutes != nil {
		m.selectedRoutes.mu.Lock()
		quarantined := m.selectedRoutes.roleState(name).integrityQuarantined
		m.selectedRoutes.mu.Unlock()
		if quarantined {
			return m.selectedRoutes.retryQuarantinedRole(ctx, name)
		}
	}
	m.mu.Lock()
	// A desired role without a process must always be restartable, including
	// when it carries no error text and no pending start: that combination is
	// exactly what an unsupervised exit used to leave behind, and it turned the
	// operator's explicit retry into a silent no-op.
	if !r.enabled {
		m.mu.Unlock()
		return nil
	}
	if r.process != nil {
		productRole, productOK := m.product.Role(name)
		driver := m.recoveryDriver
		epoch := m.underlay.Epoch
		m.bumpLocked()
		m.mu.Unlock()
		// Recovering with a live process: the transport is the supervisor's to
		// restart, but the operator's retry kicks the recovery transaction now
		// instead of waiting for an underlay epoch that may never come.
		if productOK && productRole.State == core.RoleRecovering && driver != nil && epoch != 0 {
			m.mu.Lock()
			current, exists := m.roles[name]
			kick := exists && !current.recoveryInFlight
			if kick {
				current.recoveryInFlight = true
				m.roles[name] = current
			}
			m.mu.Unlock()
			if kick {
				go func() {
					_ = m.recoverRole(driver, name, productRole.Operation, epoch)
				}()
			}
		}
		return nil
	}
	r.lastError = ""
	m.bumpLocked()
	m.mu.Unlock()
	return m.startRoleProcess(ctx, name)
}

func (m *Manager) stopToad(socket string) {
	if socket == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_, _ = (toadctl.Client{Socket: socket}).Call(ctx, toadctl.Request{Version: toadctl.ProtocolVersion, Method: "Stop"})
}

func (m *Manager) subscribeToad(name string, p Process, socket string) {
	if socket == "" {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// The production Toad creates control.sock only after protocol startup and
	// route-target discovery. OpenConnect may legitimately take tens of
	// seconds, so a single early dial must not permanently demote the role to
	// state-file-only observation. Keep compatibility polling while retrying
	// the authoritative stream; it exits as soon as streaming takes over.
	go m.watchState(name, p)

	for {
		err := (toadctl.Client{Socket: socket}).Subscribe(ctx, "core-"+name, func(snapshot toadctl.Snapshot) error {
			live, accepted := m.observeToadSnapshotForProcess(name, p, snapshot)
			if !live {
				return context.Canceled
			}
			if accepted {
				m.scheduleValidation(name, p)
				m.scheduleRouteTargetRecovery(name, p)
			}
			return nil
		})
		if err == nil || errors.Is(err, context.Canceled) {
			return
		}
		m.mu.Lock()
		r, ok := m.roles[name]
		live := ok && r.process == p
		m.mu.Unlock()
		if !live {
			return
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (m *Manager) observeCompatibilityStateForProcess(name string, p Process, published state.Snapshot) (live bool, accepted bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	current, ok := m.roles[name]
	if !ok || current.process != p || current.streamed {
		return false, false
	}
	if current.stateValid && sameState(current.observed, published) {
		return true, false
	}
	current.observed, current.stateValid = published, true
	if published.RouteReady {
		current.everRouteReady = true
	}
	if published.RouteReady && published.Session.Connected {
		if backoff := m.backoffs[name]; backoff != nil {
			backoff.MarkReady(time.Now())
		}
	}
	m.roles[name] = current
	m.bumpLocked()

	// Compatibility state.json is still an observation from one concrete
	// process. Keep its process identity check and authoritative core ingress
	// atomic so a replaced process cannot publish after BeginToadGeneration.
	return true, m.product.ObserveToad(name, toadSnapshot(published))
}

func (m *Manager) observeToadSnapshotForProcess(name string, p Process, snapshot toadctl.Snapshot) (live bool, accepted bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	r, ok := m.roles[name]
	if !ok || r.process != p {
		return false, false
	}
	r.observed = stateFromToadSnapshot(name, r.cfg, snapshot)
	r.stateValid = true
	r.streamed = true
	if snapshot.RouteReady {
		r.everRouteReady = true
	}
	m.roles[name] = r
	m.bumpLocked()

	// Keep process identity and authoritative generation observation in one
	// critical section. Otherwise an old Validate/Subscribe reply can race a
	// replacement process after BeginToadGeneration reset the core generation.
	return true, m.product.ObserveToad(name, snapshot)
}

func (m *Manager) scheduleRouteTargetRecovery(name string, p Process) {
	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok || r.process != p || !r.enabled || !r.stateValid || r.observed.RouteReady ||
		!r.everRouteReady || r.recoveryInFlight || m.restartHandoffPending[name] || m.suspended {
		m.mu.Unlock()
		return
	}
	// 09G-W4.4: a role staged for a profile switch owns no ordinary route
	// target yet, so there is no managed target to recover. The switch
	// deadline owns its failure path.
	if r.profileWarmupID != "" {
		m.mu.Unlock()
		return
	}
	autoRecovery, driver := m.autoRecovery, m.recoveryDriver
	epoch := m.underlay.Epoch
	underlayAvailable := m.underlay.IPv4 != nil || m.underlay.IPv6 != nil
	if !autoRecovery || driver == nil || epoch == 0 || !underlayAvailable {
		m.mu.Unlock()
		return
	}
	r.recoveryInFlight = true
	m.roles[name] = r
	m.mu.Unlock()

	reason := r.observed.Reason
	if reason == "" {
		reason = "managed route target lost structural readiness"
	}
	if !m.product.MarkRecovering(name, reason) {
		m.mu.Lock()
		if current, exists := m.roles[name]; exists && current.process == p {
			current.recoveryInFlight = false
			m.roles[name] = current
		}
		m.mu.Unlock()
		return
	}
	productRole, ok := m.product.Role(name)
	if !ok {
		m.mu.Lock()
		if current, exists := m.roles[name]; exists && current.process == p {
			current.recoveryInFlight = false
			m.roles[name] = current
		}
		m.mu.Unlock()
		return
	}
	go m.recoverRole(driver, name, productRole.Operation, epoch)
}

func (m *Manager) scheduleValidation(name string, p Process) {
	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok || r.process != p || !r.enabled || !r.stateValid || !r.observed.RouteReady ||
		r.validationInFlight {
		m.mu.Unlock()
		return
	}
	underlay := m.underlay
	productRole, productOK := m.product.Role(name)
	// A Recovering role blocks validation only while a recovery transaction is
	// actively mutating state: a worker in flight or an armed retry. A
	// replacement handoff is a wait-state, not a worker — its designed exit is
	// exactly this hand-back on the replacement's first RouteReady snapshot
	// (watchRestartHandoff remains the deadline backstop). And
	// Recovering-without-a-transaction is an orphaned state — e.g. endpoint
	// resolution pending on an underlay epoch that never changes again — that
	// nothing else will ever act on; the next accepted RouteReady snapshot is
	// its only way back into the validation/activation pipeline.
	recoveryTransactionLive := r.recoveryInFlight || m.recoveryRetryPending[name]
	if !productOK ||
		underlay.Epoch == 0 || (underlay.IPv4 == nil && underlay.IPv6 == nil) ||
		productRole.ValidatedEpoch == underlay.Epoch ||
		recoveryTransactionLive {
		m.mu.Unlock()
		return
	}
	// A RouteReady snapshot from a replacement generation is the hand-off
	// point from asynchronous full-restart recovery to the normal validation
	// and activation pipeline.
	r.recoveryInFlight = false
	delete(m.restartHandoffPending, name)
	r.validationInFlight = true
	m.roles[name] = r
	m.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		m.mu.Lock()
		verifier := m.interfaceOwnership
		iface := ""
		if current, currentOK := m.roles[name]; currentOK && current.process == p && current.cfg != nil {
			iface = current.cfg.Interface
		}
		m.mu.Unlock()
		if verifier != nil && iface != "" {
			ownership, err := verifier.EnsureUnmanaged(ctx, iface)
			m.mu.Lock()
			m.managedOwnership[name] = ownership
			current, currentOK := m.roles[name]
			if currentOK && current.process == p && err != nil {
				current.lastError = err.Error()
				m.roles[name] = current
				m.bumpLocked()
			}
			m.mu.Unlock()
			if err != nil || (ownership.Present && ownership.Managed) {
				m.product.MarkRecovering(name, "NetworkManager owns managed Toad interface")
				m.finishValidationSchedule(name, p)
				return
			}
		}

		err := m.ValidateRole(ctx, name)
		if err == nil {
			m.mu.Lock()
			if current, exists := m.roles[name]; exists && current.process == p {
				current.validationPendingEpoch = 0
				m.roles[name] = current
			}
			// The session healed through the soft validation path; a stale
			// recovery-retry backoff from a previous outage must not delay
			// the next escalation.
			delete(m.recoveryBackoffs, name)
			// 09G-W4.4: a role staged for a profile switch becomes READY but
			// stays unpublished. Promotion after the switch commit performs
			// the ordinary activation exactly once.
			warmed, warmupID := false, ""
			if current, exists := m.roles[name]; exists && current.process == p && current.profileWarmupID != "" {
				current.profileWarmupReady = true
				warmupID = current.profileWarmupID
				m.roles[name] = current
				m.bumpLocked()
				warmed = true
			}
			m.mu.Unlock()
			if warmed {
				Debugf("role %q is warm-ready for the profile switch %s", name, warmupID)
				m.finishValidationSchedule(name, p)
				return
			}
			err = m.activateReadyRole(ctx, name)
		}
		m.finishValidationSchedule(name, p)
		if err != nil {
			if errors.Is(err, core.ErrValidationPending) {
				m.mu.Lock()
				warmup := false
				if current, exists := m.roles[name]; exists && current.process == p {
					current.validationPendingEpoch = underlay.Epoch
					warmup = current.profileWarmupID != ""
					m.roles[name] = current
				}
				autoRecovery, driver := m.autoRecovery, m.recoveryDriver
				m.mu.Unlock()
				if warmup {
					// 09G-W4.4: the profile-switch deadline owns a staged
					// role's failure path; a core-driven transport restart
					// would publish state the switch has not committed.
					m.product.MarkRecovering(name, err.Error())
					return
				}
				// A live, structurally ready Toad may need time for its
				// protocol session to become healthy. Keep the role
				// recoverable and let a later snapshot hand back into the
				// normal validation/activation path without forcing another
				// transport restart.
				m.product.MarkRecovering(name, err.Error())
				// A stale session behind an intact route target will not heal
				// by re-validating: the Toad must recreate the session. Arm the
				// bounded recovery retry so DecideRole can restart the transport
				// after backoff instead of waiting for a handshake the session
				// can no longer send.
				if autoRecovery && driver != nil {
					if role, ok := m.product.Role(name); ok && role.Toad.State == "reconnecting" {
						m.scheduleRecoveryRetry(driver, name, role.Operation, underlay.Epoch)
					}
				}
				return
			}
			m.mu.Lock()
			autoRecovery, driver := m.autoRecovery, m.recoveryDriver
			epoch := m.underlay.Epoch
			m.mu.Unlock()
			if autoRecovery && driver != nil && m.product.MarkRecovering(name, err.Error()) {
				if role, ok := m.product.Role(name); ok {
					go m.recoverRole(driver, name, role.Operation, epoch)
				}
			}
		}
	}()
}

func (m *Manager) activateReadyRole(ctx context.Context, name string) error {
	m.mu.Lock()
	// 09G-W4.4: a warmup role must never publish its ordinary Leshy zone — the
	// staged tunnel becomes the active profile's default only through
	// promoteProfileWarmup after the switch commit.
	if current, exists := m.roles[name]; exists && current.profileWarmupID != "" {
		m.mu.Unlock()
		return fmt.Errorf("role %q is prepared for a profile switch and cannot publish yet", name)
	}
	autoRecovery, driver := m.autoRecovery, m.recoveryDriver
	epoch := m.underlay.Epoch
	m.mu.Unlock()
	if !autoRecovery || driver == nil {
		return nil
	}
	role, ok := m.product.Role(name)
	if !ok {
		return fmt.Errorf("unknown product role %q", name)
	}
	finishRecovery := func() {
		current, exists := m.product.Role(name)
		if !exists {
			return
		}
		if current.Recovery.Step != "" || current.Recovery.Operation != 0 ||
			current.Recovery.Epoch != 0 || current.Recovery.Attempt != 0 ||
			current.Recovery.LastError != "" {
			_ = m.product.SetRecovery(name, core.RecoveryState{}, core.RoleReady, "recovery complete")
		}
	}
	if role.Endpoint.AppliedUnderlayEpoch == epoch && role.Endpoint.State == "ready" &&
		role.Publication.Published && !role.Parking.Active {
		finishRecovery()
		return nil
	}
	// A core restart may inherit fail-closed parks/checkpoint state left by the
	// previous process. Reconstruct ownership before republishing the route
	// target, then release parks only after Leshy has restored winning routes.
	if err := driver.ObserveRoutes(ctx, name); err != nil {
		return fmt.Errorf("restore route ownership for %q: %w", name, err)
	}
	if err := driver.ApplyEndpoint(ctx, name); err != nil {
		return fmt.Errorf("apply initial endpoint policy for %q: %w", name, err)
	}
	if err := driver.Publish(ctx, name); err != nil {
		return fmt.Errorf("publish initial Leshy route target for %q: %w", name, err)
	}
	if err := driver.ResyncLeshy(ctx, name); err != nil {
		return fmt.Errorf("resync initial Leshy route target for %q: %w", name, err)
	}
	if err := driver.ObserveRestoration(ctx, name); err != nil {
		return fmt.Errorf("restore selected routes for %q: %w", name, err)
	}
	finishRecovery()
	return nil
}

// SetActiveProfile validates and selects a loaded profile.
func (m *Manager) finishValidationSchedule(name string, p Process) {
	m.mu.Lock()
	current, currentOK := m.roles[name]
	if currentOK && current.process == p {
		current.validationInFlight = false
		m.roles[name] = current
	}
	m.mu.Unlock()
}

func (m *Manager) scheduleCurrentValidations() {
	m.mu.Lock()
	type candidate struct {
		name    string
		process Process
	}
	candidates := make([]candidate, 0, len(m.roles))
	for name, r := range m.roles {
		if r.enabled && r.process != nil && r.stateValid && r.observed.RouteReady {
			candidates = append(candidates, candidate{name: name, process: r.process})
		}
	}
	m.mu.Unlock()
	for _, candidate := range candidates {
		m.scheduleValidation(candidate.name, candidate.process)
	}
}

// errStaleProfileSettlement marks a settlement goroutine whose intent has been
// superseded by a newer profile or membership mutation. It is internal: the
// goroutine exits without touching processes or resources, because the newest
// settlement owns the convergence of the same roles.
var errStaleProfileSettlement = errors.New("stale profile settlement")

// profileDesiredDelta records the desired flag a profile composition replaced,
// so a failed persistence can restore both memory and the product projection.
type profileDesiredDelta struct {
	wasEnabled bool
	operation  uint64
}

// activeProfileRolesLocked returns the role set of the active profile. The
// caller holds m.mu.
func (m *Manager) activeProfileRolesLocked() map[string]bool {
	members := m.profileToRoles[m.activeProfile]
	want := make(map[string]bool, len(members))
	for _, name := range members {
		want[name] = true
	}
	return want
}

// applyActiveProfileIntentLocked rewrites every role's desired flag to match the
// active profile and persists the new intent. It is the single composition path
// shared by SetActiveProfile and the membership mutations, so adding or removing
// a role from the active profile converges exactly like a profile switch
// (PROD1, 2026-11-16 audit §2.1).
//
// The caller holds m.mu. On success the profile settlement epoch has advanced
// and the caller must schedule the returned settlement after unlocking. On
// failure every in-memory and product flag is restored and the epoch is left
// untouched, so an earlier settlement still owns its roles.
func (m *Manager) applyActiveProfileIntentLocked(ctx context.Context) (changed []string, want map[string]bool, epoch uint64, err error) {
	want = m.activeProfileRolesLocked()
	previous := make(map[string]profileDesiredDelta, len(m.roles))
	for roleName, r := range m.roles {
		previous[roleName] = profileDesiredDelta{wasEnabled: r.enabled, operation: r.operation}
		wanted := want[roleName]
		if r.enabled == wanted {
			continue
		}
		if r.enabled {
			r.operation++
		}
		r.enabled = wanted
		_ = m.product.SetRoleDesired(ctx, roleName, wanted)
		changed = append(changed, roleName)
	}
	if err = m.persistDesiredLocked(ctx); err != nil {
		m.rollbackProfileIntentLocked(ctx, previous)
		return nil, want, 0, err
	}
	m.profileSwitchEpoch++
	return changed, want, m.profileSwitchEpoch, nil
}

// rollbackProfileIntentLocked restores the desired flags captured by
// applyActiveProfileIntentLocked. The caller holds m.mu.
func (m *Manager) rollbackProfileIntentLocked(ctx context.Context, previous map[string]profileDesiredDelta) {
	for roleName, r := range m.roles {
		prev, ok := previous[roleName]
		if !ok {
			continue
		}
		r.enabled = prev.wasEnabled
		r.operation = prev.operation
		_ = m.product.SetRoleDesired(ctx, roleName, prev.wasEnabled)
	}
}

// scheduleProfileSettlement starts the asynchronous convergence of a profile or
// membership mutation. Switching stays non-blocking (a Toad teardown takes
// seconds), but the settlement is fenced by the epoch it was created with.
func (m *Manager) scheduleProfileSettlement(epoch uint64, changed []string, want map[string]bool) {
	if len(changed) == 0 {
		return
	}
	go m.settleProfileRoles(epoch, changed, want)
}

func (m *Manager) settleProfileRoles(epoch uint64, changed []string, want map[string]bool) {
	ctx := context.Background()
	var switchErrs []error
	for _, roleName := range changed {
		if want[roleName] {
			if err := m.startRoleProcessForProfile(ctx, roleName, epoch); err != nil && !errors.Is(err, errStaleProfileSettlement) {
				switchErrs = append(switchErrs, fmt.Errorf("%s: %w", roleName, err))
			}
			continue
		}
		stopErr := m.stopRoleProcessForProfile(roleName, epoch)
		if errors.Is(stopErr, errStaleProfileSettlement) {
			continue
		}
		// A departing role still gets the same teardown as an explicit
		// disconnect (publication, endpoint policy, parks, ownership
		// checkpoint): a switch that left its route target pointing at a dead
		// tunnel kept the operator's traffic blackholed until the next core
		// restart. skipIfEnabled protects a role the newest intent re-enabled
		// between the fenced stop and this release.
		releaseErr := m.releaseRoleResources(ctx, roleName, true)
		if err := errors.Join(stopErr, releaseErr); err != nil {
			switchErrs = append(switchErrs, fmt.Errorf("%s: %w", roleName, err))
		}
	}
	m.convergeEnabledRoles(epoch)
	if err := errors.Join(switchErrs...); err != nil {
		Debugf("profile settlement at epoch %d finished with errors: %v", epoch, err)
	}
}

// startRoleProcessForProfile starts a role only while the settlement that owns
// it is still the current intent and the role is still wanted.
func (m *Manager) startRoleProcessForProfile(ctx context.Context, name string, epoch uint64) error {
	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("unknown Toad %q", name)
	}
	if epoch != m.profileSwitchEpoch || !r.enabled {
		m.mu.Unlock()
		return errStaleProfileSettlement
	}
	m.mu.Unlock()
	return m.startRoleProcess(ctx, name)
}

// stopRoleProcessForProfile stops a role only while the settlement that owns it
// is still current and the role is still meant to be disabled. Explicit
// operator disconnects keep the unfenced force-stop path.
func (m *Manager) stopRoleProcessForProfile(name string, epoch uint64) error {
	return m.stopRoleProcessFenced(name, func(r *role) bool {
		return epoch == m.profileSwitchEpoch && !r.enabled
	})
}

// convergeEnabledRoles repairs a role left desired-enabled without a process by
// a superseded settlement. Only the newest settlement may run it, and only for
// roles that are not already starting, retrying or reporting an error.
func (m *Manager) convergeEnabledRoles(epoch uint64) {
	m.mu.Lock()
	if m.shuttingDown || epoch != m.profileSwitchEpoch {
		m.mu.Unlock()
		return
	}
	var stranded []string
	for name, r := range m.roles {
		if !r.enabled || r.process != nil || r.startInFlight || r.startPending || r.lastError != "" {
			continue
		}
		if r.recoveryInFlight || m.recoveryRetryPending[name] || m.startRetryPending[name] {
			continue
		}
		stranded = append(stranded, name)
	}
	m.mu.Unlock()
	for _, name := range stranded {
		if err := m.startRoleProcessForProfile(context.Background(), name, epoch); err != nil && !errors.Is(err, errStaleProfileSettlement) {
			Debugf("profile settlement could not converge role %q: %v", name, err)
		}
	}
}

// RediscoverEndpoints re-reads observed state on the next snapshot.
func (m *Manager) RediscoverEndpoints(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.roles[name]; !ok {
		return fmt.Errorf("unknown Toad %q", name)
	}
	m.bumpLocked()
	return nil
}

// ValidateRole asks the live per-Toad control endpoint to validate its current
// transport. The result is also fed through the authoritative core projection.
func (m *Manager) ValidateRole(ctx context.Context, name string) error {
	token, ok := m.product.BeginValidation(name)
	if !ok {
		return fmt.Errorf("Toad %q is not eligible for current-epoch validation", name)
	}

	m.mu.Lock()
	r, roleOK := m.roles[name]
	if !roleOK {
		m.mu.Unlock()
		return fmt.Errorf("unknown Toad %q", name)
	}
	socket := r.controlSocket
	p := r.process
	m.mu.Unlock()
	if p == nil || socket == "" {
		err := fmt.Errorf("Toad %q has no live control socket", name)
		_ = m.completeValidationForProcess(name, p, token, toadctl.ValidationResult{Healthy: false, State: "failed", Reason: err.Error()})
		return err
	}

	response, err := (toadctl.Client{Socket: socket}).Call(ctx, toadctl.Request{
		Version:    toadctl.ProtocolVersion,
		Method:     "Validate",
		Generation: token.ToadGeneration,
	})
	if err != nil {
		err = fmt.Errorf("validate Toad %q: %w", name, err)
		_ = m.completeValidationForProcess(name, p, token, toadctl.ValidationResult{Healthy: false, State: "failed", Reason: err.Error()})
		return err
	}
	if !response.OK {
		var err error
		if response.Error != nil {
			err = response.Error
		} else {
			err = fmt.Errorf("validate Toad %q failed", name)
		}
		_ = m.completeValidationForProcess(name, p, token, toadctl.ValidationResult{Healthy: false, State: "failed", Reason: err.Error()})
		return err
	}
	if response.Snapshot != nil {
		live, _ := m.observeToadSnapshotForProcess(name, p, *response.Snapshot)
		if !live {
			return fmt.Errorf("validation result for Toad %q became stale: process changed", name)
		}
	}
	if response.Validation == nil {
		err := fmt.Errorf("validate Toad %q returned no validation result", name)
		_ = m.completeValidationForProcess(name, p, token, toadctl.ValidationResult{Healthy: false, State: "failed", Reason: err.Error()})
		return err
	}
	result := *response.Validation
	if !result.Healthy {
		if !m.completePendingValidationForProcess(name, p, token, result) {
			return fmt.Errorf("validation result for Toad %q became stale", name)
		}
		return fmt.Errorf("%w: Toad %q is not healthy: %s", core.ErrValidationPending, name, result.Reason)
	}
	if !m.completeValidationForProcess(name, p, token, result) {
		return fmt.Errorf("validation result for Toad %q became stale", name)
	}
	return nil
}

func (m *Manager) completePendingValidationForProcess(name string, p Process, token core.ValidationToken, result toadctl.ValidationResult) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	currentRole, ok := m.roles[name]
	if !ok || currentRole.process != p {
		return false
	}
	return m.product.CompleteValidationPending(token, result)
}

func (m *Manager) completeValidationForProcess(name string, p Process, token core.ValidationToken, result toadctl.ValidationResult) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	currentRole, ok := m.roles[name]
	if !ok || currentRole.process != p {
		return false
	}
	// CompleteValidation is the sole validation mutation boundary: it checks
	// operation, Toad generation and underlay epoch before storing the result.
	return m.product.CompleteValidation(token, result)
}

func (m *Manager) wait(name string, p Process) {
	err := p.Wait()
	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok || r.process != p {
		m.mu.Unlock()
		return
	}
	r.process = nil
	r.validationPendingEpoch = 0
	delete(m.restartHandoffPending, name)
	if err != nil {
		r.lastError = err.Error()
	} else {
		// A Toad that exits with status 0 is not a completed shutdown of the
		// role: deliberate stops clear the process handle before stopping it
		// (so this function returns early) and a disconnect flips r.enabled to
		// false. Everything that reaches this line ended on its own, for
		// example because the protocol client decided to close the session
		// after the server rejected its cookie. Such a role used to be left
		// with no process, no error and no scheduled retry - a state that the
		// recovery loop skips (it requires a live process) and that the CLI
		// retry refused to repair, stranding the role until a manual
		// disconnect/connect cycle.
		r.lastError = ""
	}
	if m.autoRecovery && r.enabled && !m.shuttingDown {
		backoff := m.backoffs[name]
		if backoff == nil {
			backoff = &supervisor.Backoff{}
			m.backoffs[name] = backoff
		}
		delay := backoff.Next()
		m.product.SetRetrySchedule(name, time.Now().Add(delay))
		m.bumpLocked()
		m.mu.Unlock()
		go m.retryAfter(name, delay)
		return
	}
	m.bumpLocked()
	m.mu.Unlock()
}

// SetAutomaticRecovery enables bounded per-role restarts. It is a process-wide
// feature gate so callers can run the compatibility phase with it disabled.
func (m *Manager) SetAutomaticRecovery(enabled bool) {
	m.mu.Lock()
	m.autoRecovery = enabled
	m.mu.Unlock()
}

// SetRecoveryDriver installs the platform/protocol adapter used by the core
// recovery state machine. The adapter is optional during compatibility mode;
// without it no disruptive recovery is attempted.
func (m *Manager) SetRecoveryDriver(driver core.RecoveryDriver) {
	m.mu.Lock()
	m.recoveryDriver = driver
	m.mu.Unlock()
}

func (m *Manager) currentUnderlay() netstate.Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.underlay
}

func (m *Manager) restartRole(ctx context.Context, name string, _ *role) error {
	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("unknown Toad %q", name)
	}
	p, socket := r.process, r.controlSocket
	if p == nil {
		// The protocol client may already be gone when a recovery transaction
		// reaches its transport step (for example after the server rejected the
		// session cookie). A full restart of a desired role must still replace
		// the transport: launch a fresh process instead of failing the
		// transaction and stranding the role without its route target.
		m.mu.Unlock()
		return m.startRoleProcess(ctx, name)
	}
	r.process = nil
	r.stateValid = false
	r.streamed = false
	r.validationPendingEpoch = 0
	r.operation++
	m.roles[name] = r
	m.bumpLocked()
	m.mu.Unlock()
	m.stopToad(socket)
	if err := p.Stop(); err != nil {
		return err
	}
	return m.ConnectRole(ctx, name)
}

func (m *Manager) retryAfter(name string, delay time.Duration) {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	<-timer.C
	m.product.SetRetrySchedule(name, time.Time{})
	_ = m.RetryRole(context.Background(), name)
}

// watchState publishes a revision when a Toad writes or updates state.json.
// Process startup and state publication are separate events, so waiting only
// for process lifecycle changes would leave subscribers stuck at Connecting.
func (m *Manager) watchState(name string, p Process) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var lastMod time.Time
	var lastSize int64 = -1
	scan := func() bool {
		m.mu.Lock()
		r, ok := m.roles[name]
		if !ok || r.process != p || r.streamed {
			m.mu.Unlock()
			return false
		}
		path := filepath.Join(r.cfg.StateDir, "state.json")
		m.mu.Unlock()
		info, err := os.Stat(path)
		if err != nil || (info.ModTime().Equal(lastMod) && info.Size() == lastSize) {
			return true
		}
		lastMod, lastSize = info.ModTime(), info.Size()
		data, err := os.ReadFile(path)
		if err != nil {
			return true
		}
		var published state.Snapshot
		if err := json.Unmarshal(data, &published); err != nil || (published.Name != "" && published.Name != name) {
			return true
		}
		live, accepted := m.observeCompatibilityStateForProcess(name, p, published)
		if live && accepted {
			m.scheduleValidation(name, p)
			m.scheduleRouteTargetRecovery(name, p)
		}
		return live
	}
	if !scan() {
		return
	}
	for range ticker.C {
		if !scan() {
			return
		}
	}
}

func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshotLocked()
}

func (m *Manager) buildUnderlaySnapshot(ctx context.Context) (netstate.Snapshot, error) {
	return underlay.DefaultSnapshot(ctx, m.SnapshotUnderlayExclusions())
}

func (m *Manager) applyUnderlayChange(change netstate.Change) {
	m.mu.Lock()
	merged, reason, materialChanged := netstate.Compare(m.underlay, change.Snapshot)
	if !materialChanged && !change.Resume {
		m.mu.Unlock()
		return
	}
	if materialChanged {
		// netstate.Compare is the sole epoch authority. The Manager stores and
		// publishes exactly that canonical snapshot; Controller must not renumber it.
		change.Snapshot = merged
		change.Reason = reason
		m.underlay = merged
		m.product.SetUnderlay(merged, reason)
		for _, current := range m.roles {
			current.validationPendingEpoch = 0
		}
	} else {
		// Resume with identical path identity refreshes observation time without
		// inventing a new epoch; validation invalidation is a separate semantic event.
		m.underlay.ObservedAt = change.Snapshot.ObservedAt
		change.Snapshot = m.underlay
		change.Reason = netstate.ChangeResumeValidation
	}
	autoRecovery, driver := m.autoRecovery, m.recoveryDriver
	suspended := m.suspended
	m.bumpLocked()
	m.mu.Unlock()

	if change.Resume {
		// Invalidate only after the fresh post-resume snapshot has been built.
		// This prevents validation against the pre-suspend underlay sample.
		m.product.RequestResumeValidation()
	}
	if suspended {
		return
	}
	go m.scheduleCurrentValidations()
	if autoRecovery && driver != nil && materialChanged && (change.Snapshot.IPv4 != nil || change.Snapshot.IPv6 != nil) {
		go m.retryPendingStarts()
		go m.recoverStaleRoles(driver, change.Snapshot.Epoch)
	}
}

func (m *Manager) queueUnderlayInvalidation(source string) {
	select {
	case m.underlayInvalidations <- netstate.Invalidation{Source: source}:
	default:
		// Raw kernel events are coalescible. The 30s audit guarantees eventual
		// convergence even if a burst fills this bounded queue.
	}
}

func (m *Manager) setObserverHealth(kind string, healthy bool, err error) {
	m.mu.Lock()
	switch kind {
	case "netlink":
		m.observers.NetlinkHealthy = healthy
		if err != nil {
			m.observers.NetlinkLastError = err.Error()
		} else if healthy {
			m.observers.NetlinkLastError = ""
		}
	case "converger":
		m.observers.UnderlayConvergerHealthy = healthy
		if err != nil {
			m.observers.ConvergerLastError = err.Error()
		} else if healthy {
			m.observers.ConvergerLastError = ""
		}
	case "sleep":
		m.observers.SleepHealthy = healthy
		if err != nil {
			m.observers.SleepLastError = err.Error()
		} else if healthy {
			m.observers.SleepLastError = ""
		}
	case "networkmanager":
		m.observers.NetworkManagerHealthy = healthy
		if err != nil {
			m.observers.NetworkManagerLastError = err.Error()
		} else if healthy {
			m.observers.NetworkManagerLastError = ""
		}
	}
	m.bumpLocked()
	m.mu.Unlock()
}

func (m *Manager) recoverStaleRoles(driver core.RecoveryDriver, epoch uint64) {
	m.mu.Lock()
	roles := make([]struct {
		name string
		op   uint64
	}, 0, len(m.roles))
	for name, r := range m.roles {
		if !r.enabled || r.process == nil || r.recoveryInFlight {
			continue
		}
		if productRole, ok := m.product.Role(name); ok && productRole.State == core.RoleRecovering {
			r.recoveryInFlight = true
			roles = append(roles, struct {
				name string
				op   uint64
			}{name: name, op: productRole.Operation})
		}
	}
	m.mu.Unlock()
	for _, role := range roles {
		m.recoverRole(driver, role.name, role.op, epoch)
	}
}

// managedRoleNames lists the marker-managed roles.
func (m *Manager) managedRoleNames() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	roles := make([]string, 0, len(m.managedSelectedRoles))
	for role, on := range m.managedSelectedRoles {
		if on {
			roles = append(roles, role)
		}
	}
	return roles
}

// requestManagedSelectedRecovery requests one managed recovery for the
// role through the same production entry the automatic supervision uses
// (08D1 §10.1). If the prerequisites are not ready it leaves the
// restorePending/frozen state unchanged; the selected-route reconciler's
// 10-second audit retries the request. recoveryInFlight prevents
// duplicates: recoverRole owns the cleanup.
//
// It returns true exactly when the recovery worker was successfully
// scheduled and false when a prerequisite prevented scheduling; existing
// production callers keep calling it and may discard the bool.
func (m *Manager) requestManagedSelectedRecovery(role, reason string) bool {
	m.mu.Lock()
	current, ok := m.roles[role]
	if !ok || !current.enabled || current.process == nil || m.recoveryDriver == nil || current.recoveryInFlight {
		m.mu.Unlock()
		return false
	}
	driver := m.recoveryDriver
	epoch := m.underlay.Epoch
	product, _ := m.product.Role(role)
	operation := product.Operation
	current.recoveryInFlight = true
	m.roles[role] = current
	m.mu.Unlock()

	if !m.product.SetRecovery(role, product.Recovery, core.RoleRecovering, reason) {
		m.mu.Lock()
		if r, ok := m.roles[role]; ok {
			r.recoveryInFlight = false
			m.roles[role] = r
		}
		m.mu.Unlock()
		return false
	}
	go func() {
		_ = m.recoverRole(driver, role, operation, epoch)
	}()
	return true
}

func (m *Manager) recoverRole(driver core.RecoveryDriver, name string, operation, epoch uint64) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	m.mu.Lock()
	m.recoveryCancels[name] = cancel
	m.mu.Unlock()
	defer func() {
		cancel()
		m.mu.Lock()
		delete(m.recoveryCancels, name)
		m.mu.Unlock()
	}()
	// A disabled role means an explicit operator action (disconnect, profile
	// switch) ended this transaction's mandate. The engine consults the same
	// predicate before committing product state, so a worker that races the
	// disconnect cannot resurrect recovery/ready state over the terminal
	// Stopped the disconnect published.
	transactionCancelled := func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		current, ok := m.roles[name]
		return !ok || !current.enabled
	}
	// 08D1 §0.8: this is the one production recovery engine and it MUST
	// carry the managed selector — without it the managed sequence is
	// unreachable outside core tests.
	err := (core.Engine{
		Controller:            m.product,
		Driver:                driver,
		Cancelled:             transactionCancelled,
		ManagedSelectedRoutes: m.managedSelected,
	}).Recover(ctx, name, operation, epoch)
	if errors.Is(err, core.ErrRecoveryCancelled) || transactionCancelled() {
		m.discardRecoveryTransaction(name)
		return err
	}
	m.trackRecoveryFailure(name, err)
	if err == nil {
		m.product.SetRetrySchedule(name, time.Time{})
		m.mu.Lock()
		delete(m.recoveryBackoffs, name)
		delete(m.recoveryRetryPending, name)
		delete(m.restartHandoffPending, name)
		if current, ok := m.roles[name]; ok {
			current.recoveryInFlight = false
			current.validationPendingEpoch = 0
			m.roles[name] = current
		}
		m.mu.Unlock()
		return nil
	}
	if errors.Is(err, parking.ErrRoutesStillParked) {
		// The worker ends here; the armed retry (recoveryRetryPending) is what
		// keeps the recovery transaction live for the validation gate.
		m.mu.Lock()
		if current, ok := m.roles[name]; ok {
			current.recoveryInFlight = false
			m.roles[name] = current
		}
		m.mu.Unlock()
		m.scheduleRecoveryRetry(driver, name, operation, epoch)
		return err
	}
	if errors.Is(err, core.ErrValidationPending) {
		// The stable route target is still authoritative; only protocol health
		// is pending. Release the recovery worker so a later healthy snapshot
		// can re-enter scheduleValidation without replaying RestartTransport.
		m.mu.Lock()
		if current, ok := m.roles[name]; ok {
			current.recoveryInFlight = false
			current.validationPendingEpoch = epoch
			m.roles[name] = current
		}
		m.mu.Unlock()
		return err
	}
	if errors.Is(err, core.ErrToadRestartPending) {
		// The old recovery transaction ends when the full process replacement
		// has been launched. The replacement runtime owns its bounded startup
		// (including the protocol-specific interface readiness timeout), and
		// Manager.wait/retryAfter owns process-level retry if startup exits.
		// Replaying Engine.Recover here would issue Quiesce/Restart against a
		// replacement whose control socket is intentionally not published yet.
		m.mu.Lock()
		if current, ok := m.roles[name]; ok {
			current.recoveryInFlight = false
			current.validationPendingEpoch = 0
			m.restartHandoffPending[name] = true
			m.roles[name] = current
		}
		m.mu.Unlock()
		m.watchRestartHandoff(driver, name, operation, epoch)
		return err
	}
	m.mu.Lock()
	if current, ok := m.roles[name]; ok {
		current.recoveryInFlight = false
		current.validationPendingEpoch = 0
		m.roles[name] = current
	}
	m.mu.Unlock()
	return err
}

// discardRecoveryTransaction drops every piece of bookkeeping a cancelled
// recovery worker left behind. The canceller (explicit disconnect) owns the
// role's terminal state, so nothing here mutates product state.
func (m *Manager) discardRecoveryTransaction(name string) {
	m.mu.Lock()
	if current, ok := m.roles[name]; ok {
		current.recoveryInFlight = false
		current.validationPendingEpoch = 0
		m.roles[name] = current
	}
	delete(m.recoveryBackoffs, name)
	delete(m.failureStreak, name)
	delete(m.recoveryRetryPending, name)
	m.mu.Unlock()
	m.product.SetRetrySchedule(name, time.Time{})
}

// watchRestartHandoff bounds the wait for a replacement toad generation. The handoff
// leaves process-level progress to the replacement, but a replacement that stays alive
// without publishing never reports a new generation: the role would remain Recovering
// for ever and the aggregate would never return to Ready. After the deadline the handoff
// is dropped and recovery is scheduled again against the live process.
func (m *Manager) watchRestartHandoff(driver core.RecoveryDriver, name string, operation, epoch uint64) {
	go func() {
		timer := time.NewTimer(time.Duration(restartHandoffDeadline.Load()))
		defer timer.Stop()
		<-timer.C

		m.mu.Lock()
		r, ok := m.roles[name]
		productRole, productOK := m.product.Role(name)
		if !ok || !productOK || !m.restartHandoffPending[name] || !r.enabled || r.process == nil ||
			productRole.Operation != operation || m.underlay.Epoch != epoch {
			m.mu.Unlock()
			return
		}
		delete(m.restartHandoffPending, name)
		r.recoveryInFlight = false
		m.roles[name] = r
		m.mu.Unlock()

		m.scheduleRecoveryRetry(driver, name, operation, epoch)
	}()
}

// failByConfiguration marks a role that cannot work without operator action: it is disabled
// and keeps the reason, so neither the retry loop nor ConnectAll hammers it again.
func (m *Manager) failByConfiguration(name string, err error) {
	m.mu.Lock()
	if current, ok := m.roles[name]; ok {
		current.enabled = false
		current.lastError = err.Error()
		m.roles[name] = current
	}
	m.bumpLocked()
	m.mu.Unlock()
	_ = m.product.SetRoleDesired(context.Background(), name, false)
	Debugf("role=%q disabled by configuration: %v", name, err)
}

// trackRecoveryFailure counts consecutive recovery failures. After three the role is marked
// Failed with the reason, which is what lets the aggregate settle on Degraded instead of
// showing Connecting for ever.
func (m *Manager) trackRecoveryFailure(name string, err error) {
	if err == nil {
		m.mu.Lock()
		delete(m.failureStreak, name)
		m.mu.Unlock()
		return
	}
	if errors.Is(err, core.ErrValidationPending) {
		// Validation-pending is the designed soft state: the recovery
		// pipeline itself is healthy and only protocol session health is
		// outstanding. It must not feed the hard-failure streak that disables
		// the role — a blocked or slow handshake keeps the role Recovering
		// with an armed retry instead of a silent auto-disconnect.
		return
	}

	m.mu.Lock()
	if m.failureStreak == nil {
		m.failureStreak = make(map[string]int)
	}
	m.failureStreak[name]++
	streak := m.failureStreak[name]
	enabled := false
	if current, ok := m.roles[name]; ok {
		enabled = current.enabled
		current.lastError = err.Error()
		m.roles[name] = current
	}
	epoch := m.underlay.Epoch
	m.mu.Unlock()

	if streak < 3 {
		return
	}
	if !enabled {
		// The role was disconnected (or switched away) before the streak
		// matured: the operator's terminal Stopped state must not be
		// overwritten with Failed from a dead transaction.
		return
	}
	Debugf("role=%q failed after %d consecutive errors: %v", name, streak, err)
	_ = m.product.SetRoleDesired(context.Background(), name, false)
	if productRole, ok := m.product.Role(name); ok {
		_ = m.product.SetRecovery(name,
			core.RecoveryState{Step: core.RecoveryStartTransport, Operation: productRole.Operation, Epoch: epoch},
			core.RoleFailed, err.Error())
	}

}

func (m *Manager) scheduleRecoveryRetry(driver core.RecoveryDriver, name string, operation, epoch uint64) {
	m.mu.Lock()
	if m.recoveryRetryPending[name] || m.underlay.Epoch != epoch {
		m.mu.Unlock()
		return
	}
	productRole, ok := m.product.Role(name)
	r, roleOK := m.roles[name]
	if !ok || !roleOK || !r.enabled || r.process == nil ||
		productRole.State != core.RoleRecovering || productRole.Operation != operation {
		m.mu.Unlock()
		return
	}
	backoff := m.recoveryBackoffs[name]
	if backoff == nil {
		backoff = &supervisor.Backoff{}
		m.recoveryBackoffs[name] = backoff
	}
	delay := backoff.Next()
	m.recoveryRetryPending[name] = true
	m.product.SetRetrySchedule(name, time.Now().Add(delay))
	m.mu.Unlock()

	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		<-timer.C

		m.mu.Lock()
		m.recoveryRetryPending[name] = false
		currentEpoch := m.underlay.Epoch
		r, roleOK := m.roles[name]
		productRole, productOK := m.product.Role(name)
		canRetry := roleOK && productOK && r.enabled && r.process != nil &&
			currentEpoch == epoch &&
			productRole.State == core.RoleRecovering &&
			productRole.Operation == operation
		m.mu.Unlock()
		m.product.SetRetrySchedule(name, time.Time{})
		if canRetry {
			// Mark the transaction live for the validation gate; recoverRole
			// clears it on every exit path once the retry finishes.
			m.mu.Lock()
			if current, exists := m.roles[name]; exists {
				current.recoveryInFlight = true
				m.roles[name] = current
			}
			m.mu.Unlock()
			m.recoverRole(driver, name, operation, epoch)
		}
	}()
}

// watchUnderlay owns canonical underlay convergence. Kernel invalidations only
// wake the coalescer; a periodic audit remains active even while subscriptions
// are healthy so a lost event cannot permanently strand desired state.
func (m *Manager) watchUnderlay(ctx context.Context) {
	go m.superviseUnderlayCoalescer(ctx)
	go m.superviseUnderlayWatch(ctx)

	audit := time.NewTicker(30 * time.Second)
	defer audit.Stop()
	m.queueUnderlayInvalidation("initial")
	for {
		select {
		case <-ctx.Done():
			return
		case <-audit.C:
			m.queueUnderlayInvalidation("audit")
		}
	}
}

func (m *Manager) superviseUnderlayCoalescer(ctx context.Context) {
	backoff := &supervisor.Backoff{}
	for {
		if ctx.Err() != nil {
			return
		}

		m.mu.Lock()
		initial := m.underlay
		m.mu.Unlock()

		c := &netstate.Coalescer{
			Settle:  250 * time.Millisecond,
			Maximum: 2 * time.Second,
			Build: func(buildCtx context.Context) (netstate.Snapshot, error) {
				snapshot, err := m.underlayBuilder(buildCtx)
				if err == nil {
					m.setObserverHealth("converger", true, nil)
				}
				return snapshot, err
			},
			Changed: func(change netstate.Change) error {
				m.applyUnderlayChange(change)
				return nil
			},
		}

		err := c.Run(ctx, m.underlayInvalidations, initial)
		if ctx.Err() != nil {
			return
		}

		// Record observer degradation. Do not silently exit.
		m.setObserverHealth("converger", false, fmt.Errorf("underlay coalescer: %w", err))

		delay := backoff.Next()
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}

		// Self-kick: after coalescer failure, immediately queue a synthetic
		// invalidation so the new coalescer attempts convergence without
		// waiting up to 30 seconds for the periodic audit.
		m.queueUnderlayInvalidation("coalescer-restart")
	}
}

func (m *Manager) superviseUnderlayWatch(ctx context.Context) {
	backoff := &supervisor.Backoff{}
	for {
		if ctx.Err() != nil {
			return
		}
		m.setObserverHealth("netlink", true, nil)
		err := m.underlayWatchFn(ctx, m.underlayInvalidations)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			err = errors.New("underlay watcher exited")
		}
		m.setObserverHealth("netlink", false, err)
		delay := backoff.Next()
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (m *Manager) ensureManagedInterfaceOwnership(ctx context.Context) {
	m.mu.Lock()
	verifier := m.interfaceOwnership
	type candidate struct {
		name    string
		iface   string
		process Process
	}
	candidates := make([]candidate, 0, len(m.roles))
	for name, r := range m.roles {
		if r.cfg != nil && r.cfg.Interface != "" {
			candidates = append(candidates, candidate{name: name, iface: r.cfg.Interface, process: r.process})
		}
	}
	m.mu.Unlock()
	if verifier == nil {
		return
	}

	for _, candidate := range candidates {
		ownership, err := verifier.EnsureUnmanaged(ctx, candidate.iface)
		if ctx.Err() != nil {
			// The watcher context was cancelled while the query was in
			// flight (monitor shutdown, manager close). Cancellation is not
			// an ownership problem: it must not block roles or mutate
			// product state.
			return
		}
		blocked := err != nil || (ownership.Present && ownership.Managed)
		reason := ""
		if err != nil {
			reason = err.Error()
		} else if ownership.Present && ownership.Managed {
			reason = "NetworkManager owns managed Toad interface"
		}

		m.mu.Lock()
		previous := m.managedOwnership[candidate.name]
		wasBlocked := m.networkManagerBlocked[candidate.name]
		m.managedOwnership[candidate.name] = ownership
		if blocked {
			m.networkManagerBlocked[candidate.name] = true
			if r, ok := m.roles[candidate.name]; ok {
				r.lastError = reason
			}
		} else {
			delete(m.networkManagerBlocked, candidate.name)
			if r, ok := m.roles[candidate.name]; ok && wasBlocked && r.lastError != "" {
				r.lastError = ""
			}
		}
		if previous != ownership || wasBlocked != blocked {
			m.bumpLocked()
		}
		process := candidate.process
		m.mu.Unlock()

		if blocked {
			m.product.MarkRecovering(candidate.name, reason)
			continue
		}
		if wasBlocked && process != nil &&
			m.product.RequestRoleValidation(candidate.name, "NetworkManager ownership restored") {
			m.scheduleValidation(candidate.name, process)
		}
	}
}

func (m *Manager) watchManagedInterfaceOwnership(ctx context.Context) {
	m.mu.Lock()
	verifier := m.interfaceOwnership
	m.mu.Unlock()
	watcher, ok := verifier.(platform.ManagedInterfaceWatcher)
	if !ok || watcher == nil {
		return
	}

	backoff := &supervisor.Backoff{}
	for {
		if ctx.Err() != nil {
			return
		}
		m.ensureManagedInterfaceOwnership(ctx)
		m.setObserverHealth("networkmanager", true, nil)
		events := make(chan struct{}, 8)
		watchErr := make(chan error, 1)
		go func() { watchErr <- watcher.WatchManagedInterfaces(ctx, events) }()

		restart := false
		for !restart {
			select {
			case <-ctx.Done():
				return
			case <-events:
				m.ensureManagedInterfaceOwnership(ctx)
				backoff.MarkReady(time.Now())
			case err := <-watchErr:
				if ctx.Err() != nil {
					return
				}
				if err == nil {
					err = errors.New("NetworkManager watcher exited")
				}
				m.setObserverHealth("networkmanager", false, err)
				restart = true
			}
		}
		delay := backoff.Next()
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (m *Manager) watchSleep(ctx context.Context) {
	m.mu.Lock()
	source := m.sleepSource
	m.mu.Unlock()
	if source == nil {
		return
	}
	backoff := &supervisor.Backoff{}
	for {
		if ctx.Err() != nil {
			return
		}
		events := make(chan platform.SleepEvent, 8)
		watchErr := make(chan error, 1)
		m.setObserverHealth("sleep", true, nil)
		go func() { watchErr <- source.Watch(ctx, events) }()

		restart := false
		for !restart {
			select {
			case <-ctx.Done():
				return
			case err := <-watchErr:
				if ctx.Err() != nil {
					return
				}
				if err == nil {
					err = errors.New("sleep watcher exited")
				}
				m.setObserverHealth("sleep", false, err)
				restart = true
			case event := <-events:
				if event.Preparing {
					m.mu.Lock()
					m.suspended = true
					m.mu.Unlock()
					continue
				}
				m.mu.Lock()
				m.suspended = false
				m.mu.Unlock()
				m.queueUnderlayInvalidation("resume")
			}
		}
		delay := backoff.Next()
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (m *Manager) SnapshotUnderlayExclusions() map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]bool, len(m.roles))
	for _, r := range m.roles {
		if r.cfg != nil {
			out[r.cfg.Interface] = true
		}
	}
	return out
}

// refreshStates performs compatibility state reads outside the manager lock.
// The running Toad subscription supersedes this path; keeping the read here
// preserves the old state-file API during the N0/N1 migration window.
func (m *Manager) refreshStates() {
	type item struct {
		name, path string
		process    Process
	}
	m.mu.Lock()
	items := make([]item, 0, len(m.roles))
	for name, r := range m.roles {
		if r.process != nil && !r.streamed {
			items = append(items, item{name, filepath.Join(r.cfg.StateDir, "state.json"), r.process})
		}
	}
	m.mu.Unlock()
	for _, it := range items {
		data, err := os.ReadFile(it.path)
		if err != nil {
			continue
		}
		var published state.Snapshot
		if json.Unmarshal(data, &published) != nil || (published.Name != "" && published.Name != it.name) {
			continue
		}
		m.mu.Lock()
		r, ok := m.roles[it.name]
		if ok && r.process == it.process && (!r.stateValid || !sameState(r.observed, published)) {
			r.observed, r.stateValid = published, true
			m.product.ObserveToad(it.name, toadSnapshot(published))
			m.bumpLocked()
			m.roles[it.name] = r
		}
		m.mu.Unlock()
	}
}

// DiagnosticSnapshot returns a snapshot with runtime diagnostics and no secrets.
func (m *Manager) DiagnosticSnapshot() Snapshot {
	snap := m.Snapshot()
	snap.BackendKind = "real"
	m.mu.Lock()
	managed := make(map[string]platform.ManagedInterfaceOwnership, len(m.managedOwnership))
	for name, state := range m.managedOwnership {
		managed[name] = state
	}
	m.mu.Unlock()
	snap.Diagnostics = &Diagnostics{
		CoreVersion:        BuildVersion,
		ProtocolVersion:    fmt.Sprintf("api/%d", APIVersion),
		Platform:           runtime.GOOS,
		SocketPath:         m.socketPath,
		ManagedInterfaces:  managed,
		DesiredStateStatus: m.desiredStateStatus,
	}
	if m.diagnostics != nil {
		status := m.diagnostics.Status()
		snap.Diagnostics.Capture = &status
	}
	return snap
}

// SetDiagnosticsDir configures the rolling capture spool. The core calls it
// once at startup with its state directory; whether records are collected is a
// persisted operator choice, not a startup flag.
func (m *Manager) SetDiagnosticsDir(dir string) error {
	collector, err := diagnostics.New(dir, diagnostics.Hooks{
		Snapshot: m.diagnosticsSnapshotText,
		HostInfo: diagnosticsHostInfo,
	})
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.diagnostics = collector
	m.mu.Unlock()
	return nil
}

// StartDiagnostics runs the collector loop until ctx is cancelled. A disabled
// collector stays idle inside the loop so the UI switch needs no restart.
func (m *Manager) StartDiagnostics(ctx context.Context) {
	m.mu.Lock()
	collector := m.diagnostics
	m.mu.Unlock()
	if collector == nil {
		return
	}
	go collector.Run(ctx)
}

// SetDiagnosticsCapture flips the operator switch, persists it and collects
// immediately when it turns on.
func (m *Manager) SetDiagnosticsCapture(ctx context.Context, enabled bool) error {
	m.mu.Lock()
	collector := m.diagnostics
	m.mu.Unlock()
	if collector == nil {
		return fmt.Errorf("diagnostics capture is not configured on this host")
	}
	if err := collector.SetEnabled(ctx, enabled); err != nil {
		return err
	}
	m.mu.Lock()
	m.bumpLocked()
	m.mu.Unlock()
	return nil
}

// BundleDiagnostics writes the spool into one archive and returns its path.
func (m *Manager) BundleDiagnostics(out string) (string, error) {
	m.mu.Lock()
	collector := m.diagnostics
	m.mu.Unlock()
	if collector == nil {
		return "", fmt.Errorf("diagnostics capture is not configured on this host")
	}
	return collector.Bundle(out)
}

// diagnosticsSnapshotText is the product state appended to the spool on every
// collection: enough to explain which role was where when a failure happened.
func (m *Manager) diagnosticsSnapshotText() string {
	snapshot := m.Snapshot()
	var builder strings.Builder
	fmt.Fprintf(&builder, "version=%s platform=%s core=%s aggregate=%s profile=%s underlay=%s\n",
		BuildVersion, runtime.GOOS, snapshot.CoreState, snapshot.AggregateState,
		snapshot.ActiveProfile, snapshot.UnderlaySummary)
	for _, role := range snapshot.Roles {
		fmt.Fprintf(&builder, "role=%s protocol=%s state=%s reason=%q route_ready=%t published=%t epoch=%d error=%q\n",
			role.ID, role.Protocol, role.State, role.Reason, role.RouteReady,
			role.Publication.Published, role.ValidatedEpoch, role.Validation.Reason)
	}
	return builder.String()
}

func diagnosticsHostInfo() string {
	host, _ := os.Hostname()
	return fmt.Sprintf("host=%s os=%s arch=%s started=%s", host, runtime.GOOS, runtime.GOARCH,
		time.Now().Format(time.RFC3339))
}

// WaitForRevision blocks until a newer revision is available or ctx is canceled.
func (m *Manager) WaitForRevision(ctx context.Context, revision uint64) (Snapshot, error) {
	for {
		m.mu.Lock()
		if m.revision > revision {
			snapshot := m.snapshotLocked()
			m.mu.Unlock()
			return snapshot, nil
		}
		changed := m.changed
		m.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return Snapshot{}, ctx.Err()
		}
	}
}

func (m *Manager) snapshotLocked() Snapshot {
	rows := make([]RoleSnapshot, 0, len(m.roles))
	for _, name := range m.namesLocked() {
		rows = append(rows, m.snapshotRoleLocked(name, m.roles[name]))
	}
	profiles := make([]string, 0, len(m.profileToRoles))
	for p := range m.profileToRoles {
		profiles = append(profiles, p)
	}
	sort.Strings(profiles)
	product := m.product.Snapshot()
	// Derive netlink_healthy from both raw watch and converger.
	obs := m.observers
	obs.NetlinkHealthy = obs.NetlinkHealthy && obs.UnderlayConvergerHealthy

	return Snapshot{
		Schema:                      2,
		Revision:                    m.revision,
		CoreState:                   product.CoreState,
		AggregateState:              product.AggregateState,
		ActiveProfile:               m.activeProfile,
		Profiles:                    profiles,
		UnderlaySummary:             underlaySummary(m.underlay),
		Underlay:                    m.underlay,
		LeshySupported:              leshyPlatformSupported(),
		ProfileDefaults:             m.profileDefaultsSnapshotLocked(),
		CompositionTransition:       m.compositionTransitionSnapshotLocked(),
		RoleConfigUpdate:            m.roleConfigUpdateRoleLocked(),
		Observers:                   obs,
		Roles:                       rows,
		StartupReady:                m.startupReady,
		ModeTransition:              m.modeTransitionNameLocked(),
		ModeTransitionIDFingerprint: m.modeTransitionIDFingerprintLocked(),
		ManagedMode:                 m.managedSocket != "",
		ModeGeneration:              m.modeGeneration,
		ActivationIDFingerprint:     m.activationIDFingerprint,
		RouteAuthorityReady:         m.routeAuthorityReadyLocked(),
		RouteAuthorityError:         m.routeAuthorityErrorLocked(),
	}
}

// SetStateDir points the manager at the hardened core state directory. It must
// be called before any managed-mode transition; startup recovery uses the same
// directory for the journal and the committed generation.
func (m *Manager) SetStateDir(dir string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stateDir = dir
}

// SetManagedModeDiagnostics records the committed generation and the
// activation fingerprint for snapshots. Full ids and the auth token never
// enter the manager's public state.
func (m *Manager) SetManagedModeDiagnostics(generation uint64, activationIDFingerprint string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.modeGeneration = generation
	m.activationIDFingerprint = activationIDFingerprint
}

// RestoreCommittedManagedState applies the post-recovery committed descriptor
// (packet §5.3). For a local install every managed field is cleared and the
// committed generation is recorded with an empty activation fingerprint; for
// a managed install the exact marker is applied and its schema2 checkpoints
// restored. Production calls it once, after transition recovery and the
// fresh committed load, and before the Leshy config gate.
func (m *Manager) RestoreCommittedManagedState(state committedManagedState) error {
	m.mu.Lock()
	m.managedSocket = ""
	m.managedActivationID = ""
	m.activationIDFingerprint = ""
	for name := range m.managedSelectedRoles {
		m.managedSelectedRoles[name] = false
	}
	m.modeGeneration = state.Generation
	m.mu.Unlock()
	if !state.Managed || state.Marker == nil {
		return nil
	}
	m.applyManagedMarker(state.Marker)
	return m.restoreManagedCheckpoints(state.Marker)
}

// MarkStartupReady flips the application-readiness flag exactly once, when
// ServeWithReady has bound and protected the control socket (08D1 §31.22).
// Later calls are no-ops: ordinary successful boot has exactly one ready
// callback.
func (m *Manager) MarkStartupReady() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.startupReady = true
}

// SetPrivilegedAuth installs the service-to-service credential (08D1 §31.6).
// The key stays in memory only; it never appears in snapshots, diagnostics
// or logs.
func (m *Manager) SetPrivilegedAuth(key []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.privilegedAuth = key
}

// checkPrivilegedAuth guards the privileged control methods (08D1 §31.6 as
// tightened by D8 §8.3). The rules:
//
//   - a development install without a StateDir has no credential: the mode
//     transactions answer persistent_state_required, a v2 route request
//     answers persistent_state_required, and only the narrow v1 route
//     compatibility branch admits the legacy peer policy;
//   - Enable/DisableManagedLeshy always require the correct bearer token —
//     no local-mode empty-token compatibility bypass;
//   - schema2 Ensure/Forget/Flush always require the correct bearer token;
//   - the temporary v1 compatibility branch admits an unauthenticated route
//     request only when no schema2 marker is active, no transition is in
//     flight and the request carries no ActivationID/ModeGeneration;
//   - wrong non-empty tokens are always a non-retryable denial with zero
//     mutation, rejected before intent parsing.
func (m *Manager) checkPrivilegedAuth(method, presented string, intent *LeshyRouteIntent) *APIError {
	m.mu.Lock()
	key := m.privilegedAuth
	schema2Active := m.managedSocket != ""
	transitionActive := m.modeTransitionInFlight
	m.mu.Unlock()

	deny := func(code, message string) *APIError {
		return &APIError{Code: code, Message: message, Role: method, Retryable: false}
	}

	if key == nil {
		// Development install without a state dir: no credential exists.
		if method == "EnableManagedLeshy" || method == "DisableManagedLeshy" {
			return deny("persistent_state_required",
				"the leshy-mode transaction requires a persistent core state directory")
		}
		if leshyRouteMethods[method] && intent.carriesActivationFence() {
			return deny("persistent_state_required",
				"v2 managed route requests require a persistent core state directory")
		}
		// Non-privileged methods and the v1 compatibility branch.
		return nil
	}
	if presented != "" {
		if verifyPrivilegedAuth(key, presented) {
			return nil
		}
		return deny("privileged_auth_required", "privileged method requires the service credential")
	}
	// Empty token.
	if method == "EnableManagedLeshy" || method == "DisableManagedLeshy" {
		return deny("privileged_auth_required",
			"the leshy-mode transaction requires the service credential")
	}
	if leshyRouteMethods[method] {
		if schema2Active || transitionActive {
			return deny("privileged_auth_required",
				"schema2 managed routing requires the service credential")
		}
		if intent.carriesActivationFence() {
			return deny("privileged_auth_required",
				"v2 managed route requests require the service credential")
		}
		// The one explicit v1 compatibility branch: no schema2 marker, no
		// transition, no fence on the wire (D8 §8.3).
		m.mu.Lock()
		m.legacyAuthRequests++
		m.mu.Unlock()
		return nil
	}
	if schema2Active {
		return deny("privileged_auth_required",
			"schema2 managed mode requires the service credential")
	}
	m.mu.Lock()
	m.legacyAuthRequests++
	m.mu.Unlock()
	return nil
}

// schema2ManagedActive reports whether the applied managed state is schema2:
// the startup restore (or a committed Enable) applied a validated schema2
// marker. The stub era is over — the marker landed with the Stage 6
// transaction and the D8 auth rules consume it.
func (m *Manager) schema2ManagedActive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.managedSocket != ""
}

// leshyPlatformSupported reports whether this platform's core integrates Leshy
// DNS publication. The bridge is wired on every manager platform (Linux native,
// Windows leshy-win and macOS legacy Leshy), so the capability follows the same
// support matrix rather than assuming Linux only.
func leshyPlatformSupported() bool {
	switch runtime.GOOS {
	case "linux", "darwin", "windows":
		return true
	default:
		return false
	}
}

func toadSnapshot(published state.Snapshot) toadctl.Snapshot {
	return toadctl.Snapshot{
		ProtocolVersion:    toadctl.ProtocolVersion,
		Generation:         published.Generation,
		State:              strings.ToLower(published.State),
		Reason:             published.Reason,
		InterfaceName:      published.Interface.Name,
		IfIndex:            published.Interface.IfIndex,
		MTU:                published.Interface.MTU,
		Addresses:          append([]string(nil), published.Interface.Addresses...),
		RouteReady:         published.RouteReady,
		SessionConnected:   published.Session.Connected,
		LastHandshakeAgeMS: published.Session.LastHandshakeAgeMS,
		RXBytes:            published.Session.RXBytes,
		TXBytes:            published.Session.TXBytes,
		Endpoint:           published.Session.Endpoint,
		UpdatedAt:          published.UpdatedAt,
	}
}

func stateFromToadSnapshot(name string, cfg *config.Config, snapshot toadctl.Snapshot) state.Snapshot {
	protocol := ""
	if cfg != nil {
		protocol = string(cfg.Protocol)
	}
	return state.Snapshot{
		Schema:     state.SchemaVersion,
		Name:       name,
		Protocol:   protocol,
		Generation: snapshot.Generation,
		State:      snapshot.State,
		Reason:     snapshot.Reason,
		RouteReady: snapshot.RouteReady,
		Interface:  state.InterfaceState{Name: snapshot.InterfaceName, IfIndex: snapshot.IfIndex, MTU: snapshot.MTU, Addresses: append([]string(nil), snapshot.Addresses...)},
		Session:    state.SessionState{Connected: snapshot.SessionConnected, LastHandshakeAgeMS: snapshot.LastHandshakeAgeMS, RXBytes: snapshot.RXBytes, TXBytes: snapshot.TXBytes, Endpoint: snapshot.Endpoint},
		UpdatedAt:  snapshot.UpdatedAt,
	}
}

func (m *Manager) snapshotRoleLocked(name string, r *role) RoleSnapshot {
	var observedState, reason string
	var routeReady bool
	var iface state.InterfaceState
	var session state.SessionState
	var generation uint64
	var pid int
	productRole, hasProductRole := m.product.Role(name)
	if r.process != nil {
		if processWithPID, ok := r.process.(interface{ PID() int }); ok {
			pid = processWithPID.PID()
		}
	}

	if r.process == nil {
		if r.enabled && r.startPending {
			observedState, reason = "Recovering", r.startReason
		} else if r.enabled && r.lastError != "" {
			observedState, reason = "Failed", r.lastError
		} else if r.lastError != "" {
			// A disabled role can also carry residue — most importantly an
			// incomplete disconnect cleanup. Hiding it would let kk doctor
			// report "cleanup residue: none" over a real leftover.
			observedState, reason = "Stopped", r.lastError
		} else {
			observedState = "Stopped"
		}
	} else {
		if !r.stateValid {
			observedState, reason = "Starting", "waiting for Toad state snapshot"
		} else {
			published := r.observed
			observedState, reason = titleState(published.State), published.Reason
			routeReady, iface, session = published.RouteReady, published.Interface, published.Session
			generation = published.Generation
		}
	}
	if hasProductRole && r.enabled && r.process != nil && r.streamed && (!r.stateValid || productRole.State != core.RoleStarting) {
		observedState = string(productRole.State)
		if productRole.Reason != "" {
			reason = productRole.Reason
		}
		if productRole.LastError != "" {
			reason = productRole.LastError
		}
	}

	actions := []string{"connect"}
	if r.enabled {
		switch observedState {
		case "Failed":
			actions = []string{"retry"}
		case "Online", "Ready", "Starting", "Degraded", "Recovering":
			actions = []string{"disconnect", "retry"}
		}
	}
	// 09G-W4.7: the effective default owner cannot be disconnected through the
	// bare action — DisconnectRole rejects it fail-closed. Advertise the VALID
	// composite action instead of an impossible one; the rejection itself stays.
	if owner, hasOwner := m.bypassOwnerLocked(); hasOwner && owner == name && r.enabled {
		actions = replaceRoleAction(actions, "disconnect", actionDisconnectAndDirect)
	}
	// 09G-W4.4: while a profile switch holds the composition, per-role
	// mutations are refused; publish no mutating action rather than one the
	// core is guaranteed to reject.
	if m.compositionTransition.Active {
		actions = []string{}
	}
	configured := make([]string, 0)
	for _, spec := range r.cfg.ConfiguredTransportEndpoints() {
		if spec.Address.IsValid() {
			configured = append(configured, spec.Address.String())
		} else {
			configured = append(configured, spec.Hostname)
		}
	}
	endpointState := endpoint.State{Configured: configured}
	if routeReady && session.Connected {
		endpointState.State = "ready"
		endpointState.AppliedUnderlayEpoch = m.underlay.Epoch
		endpointState.Live = []netip.AddrPort{}
	}
	validatedEpoch := uint64(0)
	if hasProductRole {
		validatedEpoch = productRole.ValidatedEpoch
		if productRole.Endpoint.State != "" {
			endpointState = productRole.Endpoint
		}
	}
	return RoleSnapshot{
		ID: name, Label: r.cfg.EffectiveDisplayName(), Profiles: roleProfiles(r.cfg.Profiles),
		Configured: m.roleConfiguredSnapshot(r),
		Protocol:   string(r.cfg.Protocol), State: observedState,
		LeshyIPv6: m.roleIPv6Locked(name),
		Reason:    reason, RouteReady: routeReady, Interface: iface, Session: session,
		Families: func() toadctl.RouteFamilies {
			if hasProductRole {
				return productRole.Publication.Families
			}
			return toadctl.RouteFamilies{}
		}(),
		SelectedRoutes: func() *SelectedRouteStats {
			if m.selectedRoutes == nil {
				return nil
			}
			stats := m.selectedRoutes.Diagnostics(name)
			return &stats
		}(),
		AvailableActions: actions, DesiredEnabled: r.enabled, Generation: generation, PID: pid, Operation: r.operation,
		ValidatedEpoch: validatedEpoch, Endpoint: endpointState,
		Publication: func() leshy.PublicationState {
			if hasProductRole && productRole.Publication.Zone != "" {
				return productRole.Publication
			}
			return leshy.PublicationState{}
		}(),
		Parking: func() parking.State {
			if hasProductRole {
				return productRole.Parking
			}
			return parking.State{}
		}(),
		Recovery: func() core.RecoveryState {
			if hasProductRole {
				return productRole.Recovery
			}
			return core.RecoveryState{}
		}(),
		Validation: func() toadctl.ValidationResult {
			if hasProductRole {
				return productRole.Validation
			}
			return toadctl.ValidationResult{}
		}(),
	}
}

func sameState(a, b state.Snapshot) bool {
	a.UpdatedAt = time.Time{}
	b.UpdatedAt = time.Time{}
	return reflect.DeepEqual(a, b)
}

// roleProfiles is the snapshot view of a role's memberships: default first, then the
// configured profiles without duplicates. Configurations usually name "default" explicitly,
// so appending blindly produced ["default", "default", ...] in every snapshot.
func roleProfiles(configured []string) []string {
	profiles := make([]string, 0, len(configured)+1)
	profiles = append(profiles, "default")
	for _, profile := range configured {
		if profile == "" || profile == "default" || slices.Contains(profiles, profile) {
			continue
		}
		profiles = append(profiles, profile)
	}
	return profiles
}

func (m *Manager) namesLocked() []string {
	names := make([]string, 0, len(m.roles))
	for name := range m.roles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (m *Manager) Profiles() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	profiles := make([]string, 0, len(m.profileToRoles))
	for p := range m.profileToRoles {
		profiles = append(profiles, p)
	}
	sort.Strings(profiles)
	return profiles
}

// profileDefaultsSnapshotLocked copies the durable preference map for the
// snapshot. Callers hold m.mu.
// actionDisconnectAndDirect is the W4.7 composite action: move the effective
// default route to direct through the protected handover, then disconnect.
const actionDisconnectAndDirect = "disconnect-and-direct"

// replaceRoleAction swaps one advertised action for another in place, keeping
// the display order of the surface.
func replaceRoleAction(actions []string, from, to string) []string {
	out := make([]string, 0, len(actions)+1)
	replaced := false
	for _, action := range actions {
		if action == from {
			out = append(out, to)
			replaced = true
			continue
		}
		out = append(out, action)
	}
	if !replaced {
		out = append(out, to)
	}
	return out
}

// roleConfigUpdateRoleLocked reports the role whose configuration is being
// applied. Only the technical id is published, never a path or a credential.
func (m *Manager) roleConfigUpdateRoleLocked() string {
	if !m.roleConfigUpdate.Active {
		return ""
	}
	return m.roleConfigUpdate.Role
}

// compositionTransitionSnapshotLocked is the non-secret UI view of the live
// switch token (09G-W4.4): no id, no staged role, only the phase.
func (m *Manager) compositionTransitionSnapshotLocked() CompositionTransitionSnapshot {
	if !m.compositionTransition.Active {
		return CompositionTransitionSnapshot{}
	}
	return CompositionTransitionSnapshot{
		Active: true,
		Kind:   m.compositionTransition.Kind,
		From:   m.compositionTransition.From,
		To:     m.compositionTransition.To,
	}
}

// compositionTransitionActiveLocked reports whether some profile switch owns
// the policy right now. Callers hold m.mu.
func (m *Manager) compositionTransitionActiveLocked() bool {
	return m.compositionTransition.Active
}

// rejectDuringCompositionTransitionLocked is the single gate every other
// policy mutation calls before touching policy (09G-W4.4). While a switch is
// active, a second transaction must never interleave with the staged target.
func (m *Manager) rejectDuringCompositionTransitionLocked(action string) error {
	if !m.compositionTransition.Active {
		return nil
	}
	return fmt.Errorf(
		"%s is not available while the profile switch %s -> %s is in progress",
		action, m.compositionTransition.From, m.compositionTransition.To)
}

// rejectSwitchLocked is the policyMu-held variant of the same gate: it takes
// m.mu briefly to read the token (09G-W4.4).
func (m *Manager) rejectSwitchLocked(action string) error {
	m.mu.Lock()
	err := m.rejectDuringCompositionTransitionLocked(action)
	m.mu.Unlock()
	return err
}

func (m *Manager) profileDefaultsSnapshotLocked() map[string]string {
	out := make(map[string]string, len(m.profileDefaults))
	for profile, mode := range m.profileDefaults {
		out[profile] = mode
	}
	return out
}

func (m *Manager) rebuildProfileMapLocked() {
	m.profileToRoles = make(map[string][]string)
	m.profileToRoles["default"] = m.namesLocked()
	for _, p := range m.declaredProfiles {
		if p == "" || p == "default" {
			continue
		}
		if _, ok := m.profileToRoles[p]; !ok {
			m.profileToRoles[p] = nil
		}
	}
	for name, r := range m.roles {
		for _, p := range r.cfg.Profiles {
			m.profileToRoles[p] = append(m.profileToRoles[p], name)
		}
	}
	for p := range m.profileToRoles {
		sort.Strings(m.profileToRoles[p])
	}
}

func (m *Manager) bumpLocked() {
	m.revision++
	close(m.changed)
	m.changed = make(chan struct{})
}

func (m *Manager) Close() error {
	return m.ShutdownProduct(context.Background())
}

// ShutdownProduct tears down live processes without changing persisted operator
// intent. It is used for daemon shutdown/restart, not for a user disconnect.
func (m *Manager) ShutdownProduct(ctx context.Context) error {
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		return nil
	}
	m.shuttingDown = true
	if m.monitorCancel != nil {
		m.monitorCancel()
	}
	names := m.namesLocked()
	driver := m.recoveryDriver
	m.mu.Unlock()

	var errs []error
	for _, name := range names {
		m.mu.Lock()
		r := m.roles[name]
		needsSafety := r != nil && r.enabled && r.process != nil && driver != nil
		m.mu.Unlock()
		if needsSafety {
			if err := driver.ObserveRoutes(ctx, name); err != nil {
				errs = append(errs, fmt.Errorf("%s observe routes: %w", name, err))
			} else if err := driver.Park(ctx, name); err != nil {
				errs = append(errs, fmt.Errorf("%s park routes: %w", name, err))
			} else if err := driver.Withdraw(ctx, name); err != nil {
				errs = append(errs, fmt.Errorf("%s withdraw publication: %w", name, err))
			}
		}
		if err := m.stopRoleProcess(name); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// ReleaseProduct performs the graceful-stop teardown: the same clean network
// state an explicit DisconnectAll leaves (publications, endpoint policies,
// table sentinels, parks, ownership checkpoints gone), then processes stop.
// Persisted operator intent is kept, so the next start reconnects the desired
// roles. The restart-safe counterpart is ShutdownProduct, which parks
// fail-closed for a transient restart.
func (m *Manager) ReleaseProduct(ctx context.Context) error {
	m.mu.Lock()
	if m.shuttingDown {
		m.mu.Unlock()
		return nil
	}
	m.shuttingDown = true
	if m.monitorCancel != nil {
		m.monitorCancel()
	}
	names := m.namesLocked()
	m.mu.Unlock()

	var errs []error
	for _, name := range names {
		stopErr := m.stopRoleProcess(name)
		releaseErr := m.releaseRoleResources(ctx, name, false)
		// Graceful stop must not leave product-side Recovering/Starting rows
		// behind: the aggregate is still served until the process exits.
		_ = m.product.SetRecovery(name, core.RecoveryState{}, core.RoleStopped, "stopped")
		_ = m.product.SetRetrySchedule(name, time.Time{})
		if err := errors.Join(stopErr, releaseErr); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// RestartMarkerPath is the file the restart orchestration touches before
// "systemctl restart kikimora-core". While it exists at SIGTERM the stop is
// transient and the fail-closed parks must survive it; an ordinary stop must
// release the network. The unit's ExecStopPost removes the marker so a crashed
// restart cannot turn a later plain stop into a fail-closed one.
func RestartMarkerPath() string {
	if p := os.Getenv("KIKIMORA_RESTART_MARKER"); p != "" {
		return p
	}
	return "/run/kikimora/core-restart.pending"
}

func aggregateState(roles []RoleSnapshot) string {
	if len(roles) == 0 {
		return "Stopped"
	}
	allStopped, allReady, anyActive, anyFailed := true, true, false, false
	for _, role := range roles {
		allStopped = allStopped && role.State == "Stopped"
		allReady = allReady && (role.State == "Online" || role.State == "Ready")
		anyActive = anyActive || (role.State != "Stopped" && role.State != "Failed")
		anyFailed = anyFailed || role.State == "Failed" || role.State == "Degraded"
	}
	if allStopped {
		return "Stopped"
	}
	if allReady {
		return "Ready"
	}
	if anyFailed && anyActive {
		return "Degraded"
	}
	if anyFailed {
		return "Failed"
	}
	return "Connecting"
}

func underlaySummary(snapshot netstate.Snapshot) string {
	if snapshot.IPv4 != nil {
		if snapshot.IPv4.PreferredSrc.IsValid() {
			return fmt.Sprintf("%s · %s", snapshot.IPv4.Interface, snapshot.IPv4.PreferredSrc)
		}
		return snapshot.IPv4.Interface
	}
	if snapshot.IPv6 != nil {
		return snapshot.IPv6.Interface
	}
	return "Physical network unavailable"
}

func titleState(value string) string {
	switch strings.ToLower(value) {
	case "online":
		return "Online"
	case "ready":
		return "Ready"
	case "starting", "connecting":
		return "Starting"
	case "degraded", "recovering":
		if strings.ToLower(value) == "recovering" {
			return "Recovering"
		}
		return "Degraded"
	case "waitingforunderlay", "waiting_for_underlay":
		return "WaitingForUnderlay"
	case "failed":
		return "Failed"
	case "stopped", "disconnecting":
		return "Stopped"
	default:
		return "Starting"
	}
}

// debugTransition records a role state change, which is what a stuck connect looks like
// from the outside: the same role entering the same state over and over.
func debugTransition(role, state, reason string) {
	Debugf("role role=%q state=%q reason=%q", role, state, reason)
}

// roleCredentialError answers whether a role can authenticate at all. The cached config
// pointer may be nil for roles built from a path, so the file is reloaded then.
// credentialErrorFor answers whether a configuration can authenticate. It never touches the
// manager lock, so callers that already hold it (the startup restore) can use it too.
func credentialErrorFor(cfg *config.Config, path string) error {
	if cfg == nil && path != "" {
		loaded, err := config.Load(path)
		if err != nil {
			return fmt.Errorf("role configuration %s is not readable: %w", path, err)
		}
		cfg = loaded
	}
	if cfg == nil {
		return nil
	}
	return cfg.CredentialError()
}

func (m *Manager) roleCredentialError(name string) error {
	if m == nil || m.roles == nil {
		return nil
	}
	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok || r == nil {
		m.mu.Unlock()
		Debugf("credentials role=%q: not a managed role", name)
		return nil
	}
	cfg := r.cfg
	path := r.configPath
	m.mu.Unlock()

	err := credentialErrorFor(cfg, path)
	Debugf("credentials role=%q path=%q verdict=%v", name, path, err)
	return err
}
