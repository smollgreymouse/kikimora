// Package control implements the local Kikimora control plane. It supervises
// Toad processes; protocol implementations remain owned by kikimora-toad.
package control

import (
	"context"
	"crypto/sha256"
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
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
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
	// BypassMode is the EFFECTIVE active default owner: "direct" or a role id.
	// It stays in the snapshot for diagnostics and compatibility (09G-W4.3),
	// and it is the only value the UI may render as "what carries traffic right
	// now" — ProfileDefaults above is the per-profile PREFERENCE.
	BypassMode string `json:"bypass_mode"`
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
	underlayBuilder        func(context.Context) (netstate.Snapshot, error)
	underlayWatch          func(context.Context, chan<- netstate.Invalidation) error
	sleepSource            platform.SleepSource
	interfaceOwnership     platform.ManagedInterfaceVerifier
	endpointRulePriorities func(context.Context) ([]int, error)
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
	// disconnectAllMu serializes emergency teardown requests across the
	// intervals where policyMu must be released to cancel an older operation.
	disconnectAllMu sync.Mutex
	// roleConfigUpdateJournalMu serializes update-journal cleanup with a
	// DisconnectAll stop request that preserves the update's undo witness.
	roleConfigUpdateJournalMu sync.Mutex
	// disconnectAllPending closes ordinary mutation admission until the all-off
	// transaction and its owned-resource drain are both proven.
	disconnectAllPending bool
	// pendingStopRequest and its resolved source intent let startup suppress
	// every profile role until the existing route writer has replayed and drained
	// the durable DisconnectAll request.
	pendingStopRequest  *ProfileSwitchStopRequest
	pendingStopPrevious *PersistedDesiredState
	// endpointRulePriorities snapshots priorities already used by the host
	// routing policy database. Dynamic role creation calls it while policyMu is
	// held so two imports cannot allocate the same number.
	endpointRulePriorities func(context.Context) ([]int, error)
	// profileCompositionCommitHook is a narrow fault-injection seam for tests
	// that exercise an ambiguous durable commit-phase write.
	profileCompositionCommitHook func(string) error
	// profileCompositionCleanupHook injects committed-journal cleanup failures in
	// tests. Cleanup is retryable and never reverses an acknowledged commit.
	profileCompositionCleanupHook func(string) error
	// managedRoleRetirementStageHook is a test-only process-crash seam for the
	// durable retirement boundaries. Production leaves it nil.
	managedRoleRetirementStageHook func(string)
	// profileCompositionNeedsRestart keeps policy authority quarantined after
	// an ambiguous profile commit write, even if the journal cannot be read.
	profileCompositionNeedsRestart bool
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
	// bypassTransitionEpoch fences requests that resolved the catch-all owner
	// before waiting on a selected-route applyMu. It advances when admission is
	// closed and when a closed fence is reopened, including a proven rollback.
	bypassTransitionEpoch uint64
	// policyAuthorityBlockers records independent failed-proof owners. A proof
	// may clear only its own domain/owner; route admission stays closed while
	// any blocker remains. policyAuthorityError is a compatibility diagnostic
	// view of the oldest blocker for snapshots and existing logs.
	policyAuthorityBlockers        map[policyAuthorityBlockerKey]policyAuthorityBlocker
	policyAuthorityBlockerSequence uint64
	policyAuthorityError           string
	// bypassHandoverBlockers are independently owned authority blockers. A
	// successful handover removes only the key for its source, operation and
	// activation; unrelated policy quarantine remains untouched.
	bypassHandoverBlockers map[bypassHandoverBlockerKey]string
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
	// bypassRecoveryWake is the single Manager-owned handover retry signal.
	// The executor reads the durable handover journal before every retry; a
	// route observer may wake it but never performs handover work itself.
	bypassRecoveryWake   chan struct{}
	bypassRecoveryCancel context.CancelFunc
	bypassRecoveryDone   chan struct{}
	// desiredDefaultPolicyProven is a runtime-only proof that the published
	// desired/profile/default intent is consistent with the effective routing
	// policy. It starts closed and is never persisted as readiness state.
	desiredDefaultPolicyProven     bool
	desiredDefaultPolicyProofState desiredDefaultPolicyProofState
	// desiredDefaultPolicyRequired is set when production startup begins or a
	// proof is first requested. Once required, ordinary policy mutations remain
	// fenced until the current desired/default state has a successful proof.
	desiredDefaultPolicyRequired bool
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
	startupModeRecovery     *startupModeRecovery
	// desiredRenderSnapshot is the exact durable desired view selected by the
	// startup/transaction owner. Leshy rendering uses it to keep a configured
	// bypass owner dormant while that snapshot is all-off; role processes are
	// never consulted to infer the effective owner.
	desiredRenderSnapshot *PersistedDesiredState
	activeProfile         string
	profileToRoles        map[string][]string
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
	failureIdentity       map[string]recoveryFailureIdentity
	recoveryRetryPending  map[string]bool
	recoveryCancels       map[string]context.CancelFunc
	recoveryCancelOwners  map[string]*managedRecoveryReservation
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
	// startupConnectRoleJournalID retains a direct-to-owner ConnectRole journal
	// until its scoped Leshy reload and route proof complete during startup.
	startupConnectRoleJournalID string
	// startupProfileDefaultJournalID retains a set-profile-default journal
	// until its direction-specific scoped Leshy reload and route proof complete.
	startupProfileDefaultJournalID string
	// connectAllPromotionProof exists only in memory after the scoped zone
	// promotion reload and fresh route proof. The durable journal remains the
	// crash-replay authority until finalization consumes this proof.
	connectAllPromotionProof *connectAllPromotionProof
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
	reloadHook func(context.Context) error
	// leshyReloadPermit is a private, one-attempt exception for the strict
	// Leshy ExecStartPre gate while a journaled owner handover reloads the
	// router. It never changes public route authority.
	leshyStartupMu    sync.Mutex
	leshyReloadPermit *leshyReloadPermit
	// retirementReloadSHA256 is the configuration digest a permitted live
	// retirement reload loaded; the source-policy proof right after it reads
	// it instead of repeating the restart. Guarded by leshyStartupMu.
	retirementReloadSHA256          *[sha256.Size]byte
	verifiedLeshyStartupPolicyProof *verifiedLeshyStartupPolicyProof
	leshyStartupObserver            StartupLeshyObserver
	leshyStartupTraceMu             sync.Mutex
	lastLeshyStartupTrace           string
	monitorCancel                   context.CancelFunc
	recoveryDriver                  core.RecoveryDriver
	interfaceOwnership              platform.ManagedInterfaceVerifier
	managedOwnership                map[string]platform.ManagedInterfaceOwnership
	networkManagerBlocked           map[string]bool
	desiredStore                    DesiredStateStore
	desiredStateStatus              string
	diagnostics                     *diagnostics.Collector
	shuttingDown                    bool
	underlayInvalidations           chan netstate.Invalidation
	underlayBuilder                 func(context.Context) (netstate.Snapshot, error)
	underlayWatchFn                 func(context.Context, chan<- netstate.Invalidation) error
	sleepSource                     platform.SleepSource
	observers                       ObserverState
	suspended                       bool
	selectedRoutes                  *SelectedRouteManager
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
	startupReady      bool
	bootstrapReadOnly bool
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
	processExitFence       *managedProcessExitFence
	lastError              string
	enabled                bool // desired state: true = should be running
	observed               state.Snapshot
	stateValid             bool
	streamed               bool
	controlSocket          string
	operation              uint64
	validationInFlight     bool
	recoveryInFlight       bool
	recoveryReservation    *managedRecoveryReservation
	recoveryPendingEpoch   uint64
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

// managedProcessExitFence records the lifetime of one exact Toad process.
// Selected-route admission and recovery finalization consult the same atomic
// marker so a Wait result observed before policy serialization invalidates
// proof for that process immediately.
type managedProcessExitFence struct {
	process Process
	exited  atomic.Bool
}

var errManagedProcessExitObserved = errors.New("managed process exit observed during recovery")
var errRoleProcessChanged = errors.New("role process changed before validation")

func (f *managedProcessExitFence) exitedFor(process Process) bool {
	return f != nil && process != nil && f.process == process && f.exited.Load()
}

// startupValidationIdentity pins the ordinary post-restart activation to the
// Toad generation and underlay that completed validation. validationInFlight
// is the manager-side owner that prevents a managed recovery reservation from
// starting a competing restore until activation finishes.
type startupValidationIdentity struct {
	process        Process
	operation      uint64
	toadGeneration uint64
	underlayEpoch  uint64
}

// managedRecoveryIdentity binds a selected-route recovery to the exact routing
// authority and runtime observed before the recovery worker starts. For a
// process-exit recovery, identity remains the immutable source identity while
// expectedIdentity records a replacement only after withdrawal is authorized.
type managedRecoveryIdentity struct {
	Role                    string
	ActivationID            string
	ModeGeneration          uint64
	SelectedRouteGeneration uint64
	ToadGeneration          uint64
	Operation               uint64
	UnderlayEpoch           uint64
}

type managedRecoveryReservation struct {
	identityMu          sync.RWMutex
	identity            managedRecoveryIdentity
	expectedIdentity    managedRecoveryIdentity
	expectedIdentitySet bool
	action              core.RecoveryAction
	// attemptRevision, pendingAction and process-exit fields are protected by
	// Manager.mu. A completed worker may hand the same reservation to a new
	// attempt; callbacks from an older revision cannot commit or release it.
	attemptRevision           uint64
	pendingAction             core.RecoveryAction
	processExitRevision       uint64
	processExitToadGeneration uint64
	processExitProcess        Process
	processExitQuiesceProof   managedProcessExitQuiesceProofState
	sourceProcess             Process
	expectedProcess           Process
	sourceRoutes              []routing.SelectedRoute
	selectedWithdrawnAttempt  uint64
	quiescedAttempt           uint64
	endpointAppliedAttempt    uint64
	replacementAllowed        bool
	replacementAllowedAttempt uint64
	replacementLaunchAttempt  uint64
	handoffPending            bool
	retryPending              bool
}

type deferredValidationAttemptContextKey struct{}

type deferredValidationAttempt struct {
	role        string
	reservation *managedRecoveryReservation
	attempt     uint64
}

// recoveryFailureIdentity fences the hard-failure threshold to one exact
// recovery attempt lineage. A new Toad generation, desired operation,
// activation, mode or underlay epoch starts a fresh streak; a stale worker can
// never disable or fail the replacement role.
type recoveryFailureIdentity struct {
	operation               uint64
	toadGeneration          uint64
	underlayEpoch           uint64
	activationID            string
	modeGeneration          uint64
	selectedRouteGeneration uint64
	process                 Process
	reservation             *managedRecoveryReservation
	attemptRevision         uint64
}

func (i recoveryFailureIdentity) same(other recoveryFailureIdentity) bool {
	return i.operation == other.operation && i.toadGeneration == other.toadGeneration &&
		i.underlayEpoch == other.underlayEpoch && i.activationID == other.activationID &&
		i.modeGeneration == other.modeGeneration && i.selectedRouteGeneration == other.selectedRouteGeneration &&
		i.process == other.process && i.reservation == other.reservation && i.attemptRevision == other.attemptRevision
}

func (r *managedRecoveryReservation) currentIdentity() managedRecoveryIdentity {
	if r == nil {
		return managedRecoveryIdentity{}
	}
	r.identityMu.RLock()
	defer r.identityMu.RUnlock()
	if r.expectedIdentitySet {
		return r.expectedIdentity
	}
	return r.identity
}

// compositionTransition is the in-memory token of one in-flight profile
// switch (09G-W4.4). It is what lets SetActiveProfile release policyMu while
// waiting for a target Toad without admitting another policy transaction: every
// profile/membership/default/role-config mutation checks Active under m.mu and
// rejects. ID never reaches the UI snapshot; From/To are diagnostics.
type compositionTransition struct {
	Active          bool
	Kind            string // "profile-switch"
	ID              string
	From            string
	To              string
	StagedRole      string
	FromDefault     string
	ToDefault       string
	Intent          string
	PreviousDesired PersistedDesiredState
	TargetDesired   PersistedDesiredState
	Cancel          context.CancelFunc
	Done            chan struct{}
}

// bypassTransition describes one in-flight global default-route owner switch
// (AUD2 §3.3). While Active, the selected-route resolver denies every
// external bypass intent: neither From nor To is routable until the switch
// commits or rolls back.
type bypassTransition struct {
	Active       bool
	From         string
	To           string
	OperationID  string
	ActivationID string
}

// bypassHandoverBlockerKey identifies the exact protected transfer whose
// completion may clear one route-authority blocker.
type bypassHandoverBlockerKey struct {
	SourceRole   string
	OperationID  string
	ActivationID string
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
	endpointRulePriorities := deps.endpointRulePriorities
	if endpointRulePriorities == nil {
		endpointRulePriorities = observedEndpointRulePriorities
	}
	m := &Manager{
		launcher:               launcher,
		endpointRulePriorities: endpointRulePriorities,
		roles:                  make(map[string]*role),
		revision:               1,
		activeProfile:          "default",
		profileToRoles:         make(map[string][]string),
		socketPath:             socketPath,
		changed:                make(chan struct{}),
		underlayInvalidations:  make(chan netstate.Invalidation, 64),
		backoffs:               make(map[string]*supervisor.Backoff),
		configDir:              configDirectory(paths),
		recoveryBackoffs:       make(map[string]*supervisor.Backoff),
		recoveryRetryPending:   make(map[string]bool),
		recoveryCancels:        make(map[string]context.CancelFunc),
		bypassRecoveryWake:     make(chan struct{}, 1),
		startBackoffs:          make(map[string]*supervisor.Backoff),
		startRetryPending:      make(map[string]bool),
		restartHandoffPending:  make(map[string]bool),
		managedOwnership:       make(map[string]platform.ManagedInterfaceOwnership),
		managedSelectedRoles:   make(map[string]bool),
		networkManagerBlocked:  make(map[string]bool),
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
	// 09G-W4.1: load the durable per-profile default preference. The production
	// constructor defers semantic validation until managed lifecycle replay has
	// reconciled any resources_clean retirement.
	if m.configDir != "" {
		defaults, defaultsErr := config.ReadProfileDefaults(m.configDir)
		if defaultsErr != nil {
			return nil, fmt.Errorf("load profile defaults: %w", defaultsErr)
		}
		m.profileDefaults = defaults.Profiles
	} else {
		m.profileDefaults = map[string]string{}
	}
	if deps.restorePolicy != DeferManagedRestore {
		if err := m.ValidateProfileDefaults(); err != nil {
			return nil, err
		}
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

// ValidateProfileDefaults checks persisted preferences against the loaded
// profile composition. Production calls it after durable role lifecycle replay.
func (m *Manager) ValidateProfileDefaults() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for profile, mode := range m.profileDefaults {
		if _, profileKnown := m.profileToRoles[profile]; !profileKnown && profile != "default" {
			return fmt.Errorf("profile default %q references unknown profile %q", mode, profile)
		}
		if mode == config.BypassDirect {
			continue
		}
		roleKnown := false
		if configured, ok := m.roles[mode]; ok && configured != nil && configured.cfg != nil {
			roleKnown = slices.Contains(configured.cfg.Profiles, profile) || profile == "default"
		}
		if !roleKnown {
			return fmt.Errorf("profile default %q references role %q outside profile %q", mode, mode, profile)
		}
	}
	return nil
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
	desired := m.desiredStateLocked()
	if m.desiredStore == nil {
		snapshot := clonePersistedDesiredState(desired)
		m.desiredRenderSnapshot = &snapshot
		return nil
	}
	if err := m.desiredStore.Save(ctx, desired); err != nil {
		m.desiredStateStatus = "save failed: " + err.Error()
		return err
	}
	snapshot := clonePersistedDesiredState(desired)
	m.desiredRenderSnapshot = &snapshot
	m.desiredStateStatus = "persisted"
	m.invalidateDesiredDefaultPolicyProofLocked()
	return nil
}

// RestoreDesiredState applies persisted operator intent without rewriting the
// store. Process startup uses the same ordinary role launcher as live commands.
func (m *Manager) RestoreDesiredState(ctx context.Context, desired PersistedDesiredState) error {
	desired = m.DesiredForStartup(desired)
	m.mu.Lock()
	snapshot := clonePersistedDesiredState(desired)
	m.desiredRenderSnapshot = &snapshot
	m.mu.Unlock()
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

	m.policyMu.Lock()
	pendingConnectRoleJournal, pendingConnectRoleTarget, pendingConnectRoleErr := m.pendingStartupDirectOwnerConnectRoleTarget(ctx, desired)
	if pendingConnectRoleErr != nil {
		m.policyMu.Unlock()
		return fmt.Errorf("validate the pending direct-to-owner startup target: %w", pendingConnectRoleErr)
	}
	if pendingConnectRoleTarget {
		if blockedErr, ok := blocked[pendingConnectRoleJournal.ToDefault]; ok {
			m.policyMu.Unlock()
			return fmt.Errorf("the pending direct-to-owner target role %q cannot start: %w", pendingConnectRoleJournal.ToDefault, blockedErr)
		}
	}
	m.mu.Lock()
	pendingProfileDefault := m.startupProfileDefaultJournalID != ""
	m.mu.Unlock()
	m.mu.Lock()
	m.desiredDefaultPolicyRequired = true
	m.invalidateDesiredDefaultPolicyProofLocked()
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
			m.policyMu.Unlock()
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
				recoveryTrace("desired-intent-source source=restore-desired-state role=%q desired=%t blocked=true active_profile=%q manager_enabled=%t operation=%d mode_generation=%d profile_switch_epoch=%d desired_state_status=%q", name, false, profile, r.enabled, r.operation, m.modeGeneration, m.profileSwitchEpoch, m.desiredStateStatus)
				_ = m.product.SetRoleDesired(ctx, name, false)
				fmt.Fprintf(os.Stderr, "kikimora-core: role %q disabled: %v\n", name, err)
				continue
			}
		}
		r.enabled = enabled
		snapshotPresent := m.desiredRenderSnapshot != nil
		snapshotProfile := ""
		snapshotDesired := false
		if snapshotPresent {
			snapshotProfile = m.desiredRenderSnapshot.ActiveProfile
			snapshotDesired = m.desiredRenderSnapshot.Roles[name]
		}
		recoveryTrace("desired-intent-source source=restore-desired-state role=%q desired=%t blocked=false active_profile=%q manager_enabled=%t operation=%d mode_generation=%d profile_switch_epoch=%d desired_state_status=%q render_snapshot_present=%t render_snapshot_profile=%q render_snapshot_desired=%t", name, enabled, profile, r.enabled, r.operation, m.modeGeneration, m.profileSwitchEpoch, m.desiredStateStatus, snapshotPresent, snapshotProfile, snapshotDesired)
		_ = m.product.SetRoleDesired(ctx, name, enabled)
		if enabled {
			if !pendingConnectRoleTarget || name == pendingConnectRoleJournal.ToDefault {
				start = append(start, name)
			}
		}
	}
	m.desiredStateStatus = "restored"
	m.bumpLocked()
	m.mu.Unlock()
	if !pendingConnectRoleTarget && !pendingProfileDefault {
		if err := m.publishDesiredDefaultPolicyProofLocked(ctx); err != nil {
			m.policyMu.Unlock()
			return fmt.Errorf("prove restored desired/default routing policy: %w", err)
		}
	}
	m.policyMu.Unlock()

	var errs []error
	for _, name := range start {
		if err := m.startRoleProcess(ctx, name); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	if releaseErr := errors.Join(errs...); releaseErr != nil {
		return releaseErr
	}
	return nil
}

// StartDeferredStartupRoles starts the non-owner roles returned by a successful
// direct-to-owner ConnectAll recovery. The recovery journal and route proof are
// already finalized by the caller. Validate the desired flags under policyMu,
// then release it before starting any Toad process.
func (m *Manager) StartDeferredStartupRoles(ctx context.Context, names []string) error {
	if len(names) == 0 {
		return nil
	}
	m.policyMu.Lock()
	m.mu.Lock()
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, duplicate := seen[name]; duplicate {
			m.mu.Unlock()
			m.policyMu.Unlock()
			return fmt.Errorf("deferred startup role %q appears more than once", name)
		}
		seen[name] = struct{}{}
		role, exists := m.roles[name]
		if !exists || !role.enabled {
			m.mu.Unlock()
			m.policyMu.Unlock()
			return fmt.Errorf("deferred startup role %q is no longer in the desired composition", name)
		}
	}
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
	if err := m.rejectPolicyMutationLocked("connect every role", ""); err != nil {
		m.policyMu.Unlock()
		return err
	}
	m.mu.Lock()
	names := m.namesLocked()
	allOff := true
	for _, name := range names {
		if r := m.roles[name]; r != nil && r.enabled {
			allOff = false
			break
		}
	}
	profile := m.activeProfile
	if profile == "" {
		profile = "default"
	}
	target := m.targetDesiredLocked(profile)
	if err := m.rejectRemovalPendingDesiredTargetLocked("connect every role", target); err != nil {
		m.mu.Unlock()
		m.policyMu.Unlock()
		return err
	}
	targetDefault := m.profileDefaults[profile]
	if targetDefault == "" {
		targetDefault = config.BypassDirect
	}
	if allOff && !desiredStateAllOff(target) {
		m.mu.Unlock()
		_, err := m.runSameProfileDesiredTransitionLocked(ctx, ProfileSwitchIntentConnectAll, targetDefault, target)
		m.policyMu.Unlock()
		if err != nil {
			return err
		}
		// The transaction commits desired state and the protected default-route
		// policy. When the target default is direct, it has no staged owner to
		// start, so ConnectAll must still launch every role in the target profile.
		var errs []error
		for _, name := range names {
			if err := m.startRoleProcess(ctx, name); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
			}
		}
		return errors.Join(errs...)
	}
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
	if err := m.publishDesiredDefaultPolicyProofLocked(ctx); err != nil {
		m.policyMu.Unlock()
		return fmt.Errorf("prove desired/default policy after connecting every role: %w", err)
	}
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
	m.disconnectAllMu.Lock()
	defer m.disconnectAllMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	m.policyMu.Lock()
	reservation, err := m.reserveDisconnectAllStop()
	if err != nil {
		m.policyMu.Unlock()
		return err
	}
	m.policyMu.Unlock()
	if reservation.compositionCancel != nil {
		reservation.compositionCancel()
	}
	if reservation.roleUpdateCancel != nil {
		reservation.roleUpdateCancel()
	}
	if err := waitDisconnectWorker(reservation.compositionDone); err != nil {
		return err
	}
	if err := waitDisconnectWorker(reservation.roleUpdateDone); err != nil {
		return err
	}
	resolved, err := m.resolveAndDrainPendingStop(ctx)
	if err != nil {
		return err
	}
	if resolved != nil {
		m.mu.Lock()
		if m.compositionTransition.Active && m.compositionTransition.ID == resolved.ID {
			m.clearCompositionTransitionLocked(resolved.ID)
		}
		m.mu.Unlock()
	}

	m.policyMu.Lock()
	m.mu.Lock()
	names := m.namesLocked()
	var previous PersistedDesiredState
	if m.pendingStopPrevious != nil {
		previous = clonePersistedDesiredState(*m.pendingStopPrevious)
	} else {
		previous = m.previousDesiredLocked()
	}
	target := clonePersistedDesiredState(previous)
	for name := range target.Roles {
		target.Roles[name] = false
	}
	for _, name := range names {
		if _, exists := target.Roles[name]; !exists {
			target.Roles[name] = false
		}
	}
	m.mu.Unlock()
	operationID, err := m.runSameProfileDesiredTransitionLocked(
		ctx, ProfileSwitchIntentDisconnectAll, config.BypassDirect, target)
	if err != nil {
		m.policyMu.Unlock()
		return err
	}
	m.policyMu.Unlock()

	// Publish the stopped recovery view only after the durable all-off commit.
	m.mu.Lock()
	for _, name := range names {
		_ = m.product.SetRecovery(name, core.RecoveryState{}, core.RoleStopped, "disconnected")
		_ = m.product.SetRetrySchedule(name, time.Time{})
	}
	m.mu.Unlock()

	var errs []error
	for _, name := range names {
		// A failed stop must not skip release: every disabled role still needs
		// its owned resources cleaned up, and all roles are attempted.
		stopErr := m.stopRoleProcess(name)
		releaseErr := m.releaseRoleResourcesForDisconnectAll(ctx, name, true)
		if err := errors.Join(stopErr, releaseErr); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	if joined := errors.Join(errs...); joined != nil {
		return joined
	}
	if err := m.verifyRolesReleased(ctx, names); err != nil {
		return err
	}
	m.mu.Lock()
	stateDir := m.stateDir
	selectedRoutes := m.selectedRoutes
	m.mu.Unlock()
	if selectedRoutes != nil && stateDir != "" {
		journal, exists, readErr := ReadProfileSwitchJournal(stateDir)
		if readErr != nil {
			return fmt.Errorf("read disconnect-all route handover before drain: %w", readErr)
		}
		if exists && journal.BypassHandover != nil {
			drained, drainErr := selectedRoutes.DrainBypassHandoverForAllOff(ctx)
			if drainErr != nil {
				return fmt.Errorf("drain the disconnect-all route handover: %w", drainErr)
			}
			if !drained {
				return fmt.Errorf("disconnect-all route handover disappeared before all-off proof")
			}
		}
	}
	if selectedRoutes != nil {
		m.mu.Lock()
		managedRoles := make([]string, 0, len(m.managedSelectedRoles))
		for role, managed := range m.managedSelectedRoles {
			if managed {
				managedRoles = append(managedRoles, role)
			}
		}
		activationID := m.managedActivationID
		modeGeneration := m.modeGeneration
		m.mu.Unlock()
		sort.Strings(managedRoles)
		if len(managedRoles) > 0 {
			if err := selectedRoutes.verifyStartupAllOffBypassAbsence(ctx, managedRoles, activationID, modeGeneration); err != nil {
				return fmt.Errorf("prove the all-off selected-route checkpoint inventory after DisconnectAll: %w", err)
			}
		}
	}

	m.policyMu.Lock()
	if err := m.markDisconnectAllRolesReleased(operationID); err != nil {
		m.policyMu.Unlock()
		return err
	}
	finalized, err := m.finalizeProfileSwitchLocked(ctx, operationID)
	m.policyMu.Unlock()
	if err != nil {
		return err
	}
	if !finalized {
		return fmt.Errorf("disconnect-all transaction %s is committed but its route handover is still fenced", operationID)
	}
	return nil
}

func waitDisconnectWorker(done <-chan struct{}) error {
	if done == nil {
		return nil
	}
	timer := time.NewTimer(75 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		return fmt.Errorf("timed out waiting for the interrupted policy worker to settle; DisconnectAll remains pending")
	}
}

type roleResourcesReleaseVerifier interface {
	VerifyRoleResourcesReleased(context.Context, string) error
}

func (m *Manager) verifyRolesReleased(ctx context.Context, names []string) error {
	m.mu.Lock()
	driver := m.recoveryDriver
	selectedRoutes := m.selectedRoutes
	managed := m.managedSocket != ""
	m.mu.Unlock()
	verifier, hasVerifier := driver.(roleResourcesReleaseVerifier)
	if managed && (driver == nil || selectedRoutes == nil) {
		return fmt.Errorf("managed DisconnectAll has no route-resource proof owners")
	}
	for _, name := range names {
		if hasVerifier {
			if err := verifier.VerifyRoleResourcesReleased(ctx, name); err != nil {
				return fmt.Errorf("verify released resources for %s: %w", name, err)
			}
		}
		if selectedRoutes != nil {
			if rows := selectedRoutes.RegistrySnapshot(name); len(rows) != 0 {
				return fmt.Errorf("selected-route registry still owns %d rows for %s", len(rows), name)
			}
			if parks := selectedRoutes.ParkingState(name); parks.Active || parks.Count != 0 || len(parks.Prefixes) != 0 {
				return fmt.Errorf("selected-route parking still owns resources for %s", name)
			}
		}
		m.mu.Lock()
		product, exists := m.product.Role(name)
		m.mu.Unlock()
		if !exists {
			return fmt.Errorf("role %s disappeared before all-off resource proof", name)
		}
		if product.Publication.Published || product.Endpoint.State != "" || len(product.Endpoint.Configured) != 0 ||
			len(product.Endpoint.Resolved) != 0 || len(product.Endpoint.Live) != 0 ||
			product.Parking.Active || product.Parking.Count != 0 || len(product.Parking.Prefixes) != 0 {
			return fmt.Errorf("product snapshot still reports owned resources for %s", name)
		}
	}
	return nil
}

// ConnectRole enables the role and starts its process if not already running.
func (m *Manager) ConnectRole(ctx context.Context, name string) error {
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
	if err := m.rejectPolicyMutationLocked("connect a role", ""); err != nil {
		m.policyMu.Unlock()
		return err
	}
	// This check takes m.mu internally; keep it after policyMu has admitted the
	// command so a credential failure cannot bypass the server-side gate.
	if err := m.roleCredentialError(name); err != nil {
		m.failByConfiguration(name, err)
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
	allOff := true
	for _, candidate := range m.roles {
		if candidate != nil && candidate.enabled {
			allOff = false
			break
		}
	}
	active := m.activeProfile
	if active == "" {
		active = "default"
	}
	configuredDefault := m.profileDefaults[active]
	if configuredDefault == "" {
		configuredDefault = config.BypassDirect
	}
	if allOff && configuredDefault != config.BypassDirect {
		if name != configuredDefault {
			m.mu.Unlock()
			m.policyMu.Unlock()
			return fmt.Errorf("the active profile's default owner %q is dormant; connect %q, use ConnectAll, or set the default route to %q before connecting another role", configuredDefault, configuredDefault, config.BypassDirect)
		}
		target := m.desiredStateLocked()
		target.Roles[name] = true
		m.mu.Unlock()
		_, err := m.runSameProfileDesiredTransitionLocked(ctx, ProfileSwitchIntentConnectRole, configuredDefault, target)
		m.policyMu.Unlock()
		return err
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
	if err := m.publishDesiredDefaultPolicyProofLocked(ctx); err != nil {
		m.policyMu.Unlock()
		return fmt.Errorf("prove desired/default policy after connecting %q: %w", name, err)
	}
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

	_, managedReplacement, proofErr := m.managedProcessExitReplacementProofForStart(ctx, name)
	if proofErr != nil {
		return false, proofErr
	}
	if !autoRecovery || driver == nil {
		if managedReplacement {
			return false, core.ErrToadRestartPending
		}
		return true, nil
	}
	if err := driver.ApplyEndpoint(ctx, name); err != nil {
		if !isTransientStartPrerequisite(err) {
			return false, fmt.Errorf("prepare endpoint policy for Toad %q: %w", name, err)
		}
		if managedReplacement {
			// The managed recovery owner will advance the reservation revision,
			// reconstruct the accepted Process.Wait proof, and retry the complete
			// sequence. Do not start a generic callback without that proof.
			return false, core.ErrToadRestartPending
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
	proof, managedReplacement, err := m.managedProcessExitReplacementProofForStart(ctx, name)
	if err != nil {
		return err
	}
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
	if managedReplacement {
		proof, managedReplacement, err = m.managedProcessExitReplacementProofForStart(ctx, name)
		if err != nil {
			return err
		}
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
	if reservation := r.recoveryReservation; reservation != nil && reservation.action == core.ActionRestartToad {
		if !managedReplacement || proof.reservation != reservation ||
			!m.managedProcessExitReplacementLaunchCurrentLocked(name, r, proof) {
			m.mu.Unlock()
			return fmt.Errorf("%w: role %q replacement proof changed before generation start", core.ErrToadRestartPending, name)
		}
		// Issue and consume the one-shot grant in this serialized transition.
		// No endpoint-writing preparation may run between this fence and the
		// generation change below.
		reservation.replacementAllowed = true
		reservation.replacementAllowedAttempt = proof.attempt
		reservation.replacementAllowed = false
		reservation.replacementAllowedAttempt = 0
		reservation.replacementLaunchAttempt = proof.attempt
		reservation.selectedWithdrawnAttempt = 0
		reservation.quiescedAttempt = 0
		reservation.endpointAppliedAttempt = 0
	} else if managedReplacement {
		m.mu.Unlock()
		return fmt.Errorf("%w: role %q managed replacement reservation changed before generation start", core.ErrToadRestartPending, name)
	}
	_ = m.product.BeginToadGeneration(name)
	if reservation := r.recoveryReservation; reservation != nil && reservation.action == core.ActionRestartToad {
		replacement, ok := m.product.Role(name)
		if !ok {
			m.mu.Unlock()
			return fmt.Errorf("role %q disappeared while beginning its managed replacement", name)
		}
		expected := reservation.currentIdentity()
		expected.ToadGeneration = replacement.ToadGeneration
		reservation.identityMu.Lock()
		reservation.expectedIdentity = expected
		reservation.expectedIdentitySet = true
		reservation.identityMu.Unlock()
		reservation.expectedProcess = nil
	}
	path := r.configPath
	statePath := filepath.Join(r.cfg.StateDir, "state.json")
	r.stateValid = false
	// A validation worker owns one concrete Toad generation. The old process
	// may finish after this launch, but it can no longer own the replacement's
	// validation gate.
	r.validationInFlight = false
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
			if reservation := current.recoveryReservation; reservation != nil &&
				reservation.replacementLaunchAttempt == reservation.attemptRevision {
				reservation.replacementLaunchAttempt = 0
			}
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
	staleManagedReplacement := false
	if reservation := r.recoveryReservation; reservation != nil && reservation.action == core.ActionRestartToad {
		identity := reservation.currentIdentity()
		productRole, productOK := m.product.Role(name)
		staleManagedReplacement = reservation.replacementLaunchAttempt == 0 ||
			reservation.replacementLaunchAttempt != reservation.attemptRevision || !productOK ||
			r.removalPending || !productRole.Desired || productRole.Operation != identity.Operation ||
			productRole.ToadGeneration != identity.ToadGeneration || !m.managedSelectedRoles[name] ||
			m.managedActivationID != identity.ActivationID || m.modeGeneration != identity.ModeGeneration ||
			m.shuttingDown || m.suspended || m.underlay.Epoch != identity.UnderlayEpoch
	}
	if r.process != nil || !r.enabled || staleManagedReplacement {
		if reservation := r.recoveryReservation; reservation != nil && reservation.action == core.ActionRestartToad {
			reservation.replacementLaunchAttempt = 0
		}
		m.roles[name] = r
		m.bumpLocked()
		m.mu.Unlock()
		_ = p.Stop()
		if staleManagedReplacement {
			return fmt.Errorf("role %q managed replacement authorization expired while starting", name)
		}
		return nil
	}
	r.process = p
	if reservation := r.recoveryReservation; reservation != nil && reservation.action == core.ActionRestartToad {
		reservation.expectedProcess = p
		reservation.processExitQuiesceProof = managedProcessExitQuiesceProofState{}
		reservation.replacementLaunchAttempt = 0
	}
	r.controlSocket = filepath.Join(r.cfg.StateDir, "control.sock")
	r.lastError = ""
	m.bumpLocked()
	socket := r.controlSocket
	m.mu.Unlock()
	m.bindManagedProcessExitFence(name, p)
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
	// An explicit disconnect revokes any deferred RestartToad handoff at the
	// same point its durable desired=false intent is committed. A worker that is
	// already running will observe the changed reservation identity and unwind;
	// teardown below owns release of the selected-route resources.
	r.recoveryReservation = nil
	r.recoveryInFlight = false
	m.bumpLocked()
	m.mu.Unlock()
	if err := m.publishDesiredDefaultPolicyProofLocked(ctx); err != nil {
		m.policyMu.Unlock()
		return fmt.Errorf("prove desired/default policy after disconnecting %q: %w", name, err)
	}
	// R8B 2.10: the policyMu covers only validation + desired commit; the
	// long process stop/release runs without it.
	m.policyMu.Unlock()
	return m.stopAndReleaseRole(ctx, name)
}

// stopAndReleaseRole is the shared long-running half of DisconnectRole and
// managed retirement. Callers commit their own durable intent and close role
// admission before entering it; it never holds m.mu or policyMu while waiting.
func (m *Manager) stopAndReleaseRole(ctx context.Context, name string) error {
	stopErr := m.stopRoleProcess(name)
	// The role is disabled either way, so a failed stop must not skip the
	// release: owned resources would otherwise outlive the disconnect.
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
	return m.releaseRoleResourcesWithCheckpointPolicy(ctx, name, skipIfEnabled, false)
}

func (m *Manager) releaseRoleResourcesForDisconnectAll(ctx context.Context, name string, skipIfEnabled bool) error {
	return m.releaseRoleResourcesWithCheckpointPolicy(ctx, name, skipIfEnabled, true)
}

func (m *Manager) releaseRoleResourcesWithCheckpointPolicy(
	ctx context.Context,
	name string,
	skipIfEnabled bool,
	preserveEmptyCheckpoint bool,
) error {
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
	var releaseErr error
	if preserveEmptyCheckpoint && m.managedSelected(name) {
		allOffDriver, ok := driver.(core.DisconnectAllResourceReleaser)
		if !ok {
			releaseErr = fmt.Errorf("recovery driver cannot preserve the all-off selected-route checkpoint")
		} else {
			releaseErr = allOffDriver.ReleaseResourcesForDisconnectAll(releaseCtx, name)
		}
	} else {
		releaseErr = driver.ReleaseResources(releaseCtx, name)
	}
	if err := releaseErr; err != nil {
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
	delete(m.failureIdentity, name)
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
	_, roleExists := m.roles[name]
	m.mu.Unlock()
	if !roleExists {
		return fmt.Errorf("unknown Toad %q", name)
	}
	m.policyMu.Lock()
	if m.selectedRoutes != nil {
		quarantined, proofRequired, _, reservation := m.selectedRoutes.recoveryStatus(name)
		if quarantined || proofRequired {
			if reservation != nil {
				m.mu.Lock()
				current, exists := m.roles[name]
				inFlight := exists && current.recoveryInFlight
				pending := reservation.retryPending
				m.mu.Unlock()
				if inFlight || pending {
					m.policyMu.Unlock()
					return fmt.Errorf("role %q already has a managed recovery task", name)
				}
				m.releaseManagedRecoveryReservation(name, reservation, "fresh selected-route proof required")
			}
			accepted, err := m.acceptSelectedRecoveryRetry(ctx, name)
			m.policyMu.Unlock()
			if err != nil {
				return err
			}
			if accepted.created {
				attempt := m.managedRecoveryAttemptRevision(name, accepted.reservation)
				go m.recoverManagedSelectedRetry(accepted.driver, name, accepted.reservation, attempt)
			}
			return nil
		}
		if reservation != nil {
			if reservation.action == core.ActionRestartToad && m.selectedRoutes.ownsRecoveryReservation(name, reservation) {
				m.policyMu.Unlock()
				return nil
			}
			identity, err := m.currentManagedRecoveryIdentity(name)
			if err == nil && identity == reservation.currentIdentity() && m.selectedRoutes.ownsRecoveryFreeze(name, reservation) {
				m.policyMu.Unlock()
				return nil
			}
			m.mu.Lock()
			current, exists := m.roles[name]
			inFlight := exists && current.recoveryInFlight
			pending := reservation.retryPending
			m.mu.Unlock()
			if inFlight || pending {
				m.policyMu.Unlock()
				return fmt.Errorf("role %q recovery identity changed; the current task is stopping", name)
			}
			m.releaseManagedRecoveryReservation(name, reservation, "fresh selected-route proof required")
			accepted, acceptErr := m.acceptSelectedRecoveryRetry(ctx, name)
			m.policyMu.Unlock()
			if acceptErr != nil {
				return acceptErr
			}
			if accepted.created {
				attempt := m.managedRecoveryAttemptRevision(name, accepted.reservation)
				go m.recoverManagedSelectedRetry(accepted.driver, name, accepted.reservation, attempt)
			}
			return nil
		}
	}
	if err := m.rejectPolicyMutationLocked("retry a role", ""); err != nil {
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
	// A desired role without a process must always be restartable, including
	// when it carries no error text and no pending start: that combination is
	// exactly what an unsupervised exit used to leave behind, and it turned the
	// operator's explicit retry into a silent no-op.
	if !r.enabled {
		m.mu.Unlock()
		m.policyMu.Unlock()
		return nil
	}
	if r.process != nil {
		if r.recoveryReservation != nil {
			m.mu.Unlock()
			m.policyMu.Unlock()
			return nil
		}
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
		m.policyMu.Unlock()
		return nil
	}
	r.lastError = ""
	m.bumpLocked()
	m.mu.Unlock()
	m.policyMu.Unlock()
	return m.startRoleProcess(ctx, name)
}

type acceptedManagedRecovery struct {
	reservation *managedRecoveryReservation
	driver      core.RecoveryDriver
	created     bool
}

func (m *Manager) acceptSelectedRecoveryRetry(ctx context.Context, role string) (acceptedManagedRecovery, error) {
	proof, err := m.selectedRoutes.retryQuarantinedRole(ctx, role)
	if err != nil {
		return acceptedManagedRecovery{}, err
	}
	identity, err := m.currentManagedRecoveryIdentity(role)
	if err != nil {
		return acceptedManagedRecovery{}, err
	}
	if identity.Role != proof.Role || identity.ActivationID != proof.ActivationID ||
		identity.ModeGeneration != proof.ModeGeneration || identity.SelectedRouteGeneration != proof.SelectedRouteGeneration ||
		identity.ToadGeneration != proof.ToadGeneration {
		return acceptedManagedRecovery{}, fmt.Errorf("role %q identity changed after selected-route proof", role)
	}
	reservation, driver, err := m.reserveManagedRecovery(role, identity)
	if err != nil {
		return acceptedManagedRecovery{}, err
	}
	return acceptedManagedRecovery{reservation: reservation, driver: driver, created: true}, nil
}

func (m *Manager) currentManagedRecoveryIdentity(role string) (managedRecoveryIdentity, error) {
	m.mu.Lock()
	_, exists := m.roles[role]
	productRole, productOK := m.product.Role(role)
	identity := managedRecoveryIdentity{
		Role:           role,
		ActivationID:   m.managedActivationID,
		ModeGeneration: m.modeGeneration,
		UnderlayEpoch:  m.underlay.Epoch,
	}
	if productOK {
		identity.ToadGeneration = productRole.ToadGeneration
		identity.Operation = productRole.Operation
	}
	managed := m.managedSelectedRoles[role]
	selectedRoutes := m.selectedRoutes
	m.mu.Unlock()
	if !exists || !productOK || !managed || selectedRoutes == nil {
		return managedRecoveryIdentity{}, fmt.Errorf("role %q is missing managed recovery authority", role)
	}
	identity.SelectedRouteGeneration = selectedRoutes.currentGeneration(role)
	if identity.ActivationID == "" || identity.ModeGeneration == 0 || identity.SelectedRouteGeneration == 0 ||
		identity.ToadGeneration == 0 || identity.Operation == 0 || identity.UnderlayEpoch == 0 {
		return managedRecoveryIdentity{}, fmt.Errorf("role %q is missing a current managed recovery identity", role)
	}
	return identity, nil
}

func (m *Manager) managedRecoveryAttemptRevision(role string, reservation *managedRecoveryReservation) uint64 {
	if reservation == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	current, exists := m.roles[role]
	if !exists || current.recoveryReservation != reservation {
		return 0
	}
	return reservation.attemptRevision
}

func (m *Manager) reserveManagedRecovery(role string, identity managedRecoveryIdentity) (*managedRecoveryReservation, core.RecoveryDriver, error) {
	if m.selectedRoutes == nil || m.selectedRoutes.currentGeneration(role) != identity.SelectedRouteGeneration {
		return nil, nil, fmt.Errorf("role %q selected-route generation changed before recovery reservation", role)
	}
	m.mu.Lock()
	current, exists := m.roles[role]
	productRole, productOK := m.product.Role(role)
	driver := m.recoveryDriver
	if !exists || !productOK || !current.enabled || current.process == nil || driver == nil || current.validationInFlight ||
		current.recoveryInFlight || m.recoveryRetryPending[role] || current.recoveryReservation != nil ||
		!m.managedSelectedRoles[role] || m.managedActivationID != identity.ActivationID ||
		m.modeGeneration != identity.ModeGeneration || m.underlay.Epoch != identity.UnderlayEpoch ||
		productRole.ToadGeneration != identity.ToadGeneration || productRole.Operation != identity.Operation {
		m.mu.Unlock()
		return nil, nil, fmt.Errorf("role %q recovery prerequisites or identity changed before reservation", role)
	}
	previous := productRole
	reservation := &managedRecoveryReservation{
		identity:            identity,
		expectedIdentity:    identity,
		expectedIdentitySet: true,
		action:              core.ActionValidate,
		attemptRevision:     1,
		sourceProcess:       current.process,
		expectedProcess:     current.process,
	}
	current.recoveryInFlight = true
	current.recoveryReservation = reservation
	m.roles[role] = current
	m.mu.Unlock()

	if !m.product.SetRecovery(role, previous.Recovery, core.RoleRecovering, "selected-route recovery accepted") {
		m.clearManagedRecoveryReservation(role, reservation)
		return nil, nil, fmt.Errorf("role %q recovery state could not be reserved", role)
	}
	if !m.selectedRoutes.transferRecoveryFreeze(role, reservation) {
		m.product.SetRecovery(role, previous.Recovery, previous.State, previous.Reason)
		m.clearManagedRecoveryReservation(role, reservation)
		return nil, nil, fmt.Errorf("role %q selected-route freeze changed before recovery was accepted", role)
	}
	return reservation, driver, nil
}

func (m *Manager) clearManagedRecoveryReservation(role string, reservation *managedRecoveryReservation) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	current, exists := m.roles[role]
	if !exists || current.recoveryReservation != reservation {
		return false
	}
	current.recoveryReservation = nil
	current.recoveryInFlight = false
	m.roles[role] = current
	return true
}

func (m *Manager) releaseManagedRecoveryReservation(role string, reservation *managedRecoveryReservation, reason string) {
	if reservation == nil {
		return
	}
	m.selectedRoutes.requireFreshRecoveryProof(role, reservation, reason)
	m.mu.Lock()
	if current, exists := m.roles[role]; exists && current.recoveryReservation == reservation {
		current.recoveryReservation = nil
		current.recoveryInFlight = false
		m.roles[role] = current
	}
	m.mu.Unlock()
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
	accepted = m.product.ObserveToad(name, snapshot)
	if accepted {
		productRole, productOK := m.product.Role(name)
		if productOK && m.recoveryFailureThresholdReachedLocked(name, r, productRole) {
			failedState := productRole.Recovery
			failedState.Step = core.RecoveryStartTransport
			failedState.Operation = productRole.Operation
			failedState.Epoch = m.underlay.Epoch
			reason := r.lastError
			if reason == "" {
				reason = "recovery failure threshold reached; waiting for a new underlay epoch"
			}
			_ = m.product.SetRecovery(name, failedState, core.RoleFailed, reason)
		}
	}
	if accepted && r.recoveryReservation != nil && r.recoveryReservation.action == core.ActionRestartToad &&
		r.recoveryReservation.expectedProcess == p {
		r.recoveryReservation.identityMu.Lock()
		if r.recoveryReservation.expectedIdentitySet && r.recoveryReservation.expectedIdentity.ToadGeneration == 0 && snapshot.Generation != 0 {
			r.recoveryReservation.expectedIdentity.ToadGeneration = snapshot.Generation
		}
		r.recoveryReservation.identityMu.Unlock()
	}
	return true, accepted
}

func (m *Manager) scheduleRouteTargetRecovery(name string, p Process) {
	m.mu.Lock()
	r, ok := m.roles[name]
	productRole, productOK := m.product.Role(name)
	if (m.roleConfigUpdate.Active && m.roleConfigUpdate.Role == name) ||
		!ok || r.process != p || !r.enabled || !r.stateValid || r.observed.RouteReady ||
		!r.everRouteReady || r.recoveryInFlight || r.recoveryReservation != nil || m.restartHandoffPending[name] || m.suspended {
		m.mu.Unlock()
		return
	}
	if !productOK || m.recoveryFailureThresholdReachedLocked(name, r, productRole) {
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
	productRole, productOK = m.product.Role(name)
	if !productOK {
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
	if m.roleConfigUpdate.Active && m.roleConfigUpdate.Role == name &&
		m.roleConfigUpdate.SourceProcess == p {
		m.mu.Unlock()
		return
	}
	underlay := m.underlay
	productRole, productOK := m.product.Role(name)
	if r.recoveryReservation != nil {
		reservation := r.recoveryReservation
		m.mu.Unlock()
		m.kickManagedRecoveryReservation(name, p, reservation)
		return
	}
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
	if !productOK || m.recoveryFailureThresholdReachedLocked(name, r, productRole) ||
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
	activationIdentity := startupValidationIdentity{
		process:        p,
		operation:      productRole.Operation,
		toadGeneration: productRole.ToadGeneration,
		underlayEpoch:  underlay.Epoch,
	}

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

		err := m.validateRoleForProcess(ctx, name, p)
		if errors.Is(err, errRoleProcessChanged) {
			m.finishValidationSchedule(name, p)
			return
		}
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
			err = m.activateReadyRole(ctx, name, &activationIdentity)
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
			current, currentOK := m.roles[name]
			autoRecovery, driver := m.autoRecovery, m.recoveryDriver
			epoch := m.underlay.Epoch
			underlay := m.underlay
			if !currentOK || current.process != p || !current.enabled || current.recoveryInFlight ||
				current.recoveryReservation != nil || m.suspended || !autoRecovery || driver == nil || epoch == 0 ||
				(underlay.IPv4 == nil && underlay.IPv6 == nil) {
				m.mu.Unlock()
				return
			}
			// Claim the recovery while holding the same lock used by
			// recoverStaleRoles and other validation callbacks. Without this
			// reservation, an underlay event can observe Recovering after
			// MarkRecovering below and start a second worker for the same role.
			current.recoveryInFlight = true
			m.roles[name] = current
			if !m.product.MarkRecovering(name, err.Error()) {
				current.recoveryInFlight = false
				m.roles[name] = current
				m.mu.Unlock()
				return
			}
			role, roleOK := m.product.Role(name)
			if !roleOK {
				current.recoveryInFlight = false
				m.roles[name] = current
				m.mu.Unlock()
				return
			}
			m.mu.Unlock()
			go m.recoverRole(driver, name, role.Operation, epoch)
		}
	}()
}

func (m *Manager) kickManagedRecoveryReservation(name string, process Process, reservation *managedRecoveryReservation) {
	if reservation == nil {
		return
	}
	m.mu.Lock()
	current, exists := m.roles[name]
	driver := m.recoveryDriver
	if !exists || current.process != process || !current.enabled || current.recoveryReservation != reservation ||
		current.recoveryInFlight || reservation.retryPending || driver == nil {
		m.mu.Unlock()
		return
	}
	if reservation.action == core.ActionRestartToad && !reservation.handoffPending {
		m.mu.Unlock()
		return
	}
	current.recoveryInFlight = true
	reservation.attemptRevision++
	attempt := reservation.attemptRevision
	if reservation.action == core.ActionRestartToad {
		reservation.handoffPending = false
		delete(m.restartHandoffPending, name)
	}
	m.roles[name] = current
	m.mu.Unlock()
	if !m.managedRecoveryIdentityCurrent(name, reservation) {
		m.releaseManagedRecoveryReservation(name, reservation, "fresh selected-route proof required")
		return
	}
	go m.recoverManagedSelectedRetry(driver, name, reservation, attempt)
}

func (m *Manager) activateReadyRole(ctx context.Context, name string, startupIdentity *startupValidationIdentity) error {
	m.mu.Lock()
	if startupIdentity != nil && !m.startupValidationIdentityCurrentLocked(name, *startupIdentity) {
		m.mu.Unlock()
		return fmt.Errorf("%w: startup validation identity changed before activation", core.ErrValidationPending)
	}
	// 09G-W4.4: a warmup role must never publish its ordinary Leshy zone — the
	// staged tunnel becomes the active profile's default only through
	// promoteProfileWarmup after the switch commit.
	if current, exists := m.roles[name]; exists && current.profileWarmupID != "" {
		m.mu.Unlock()
		return fmt.Errorf("role %q is prepared for a profile switch and cannot publish yet", name)
	}
	stateDir := m.stateDir
	startupJournalID := m.startupConnectRoleJournalID
	startupProfileDefaultJournalID := m.startupProfileDefaultJournalID
	autoRecovery, driver := m.autoRecovery, m.recoveryDriver
	epoch := m.underlay.Epoch
	m.mu.Unlock()
	if stateDir != "" && startupJournalID != "" {
		journal, exists, err := ReadProfileSwitchJournal(stateDir)
		if err != nil {
			return fmt.Errorf("read pending startup ConnectAll before role publication: %w", err)
		}
		if exists && journal.ID == startupJournalID && journal.Intent == ProfileSwitchIntentConnectAll &&
			journal.ToDefault == name && isDirectOwnerConnectRoleJournal(journal) &&
			(journal.Phase == ProfileSwitchBypassInProgress || journal.Phase == ProfileSwitchBypassCommitted) {
			// CompleteStartupDirectOwnerConnectRole owns the owner reload and
			// the separately permitted zone promotion. Do not start a competing
			// generic ResyncLeshy while its journal/fences are active.
			return nil
		}
	}
	if stateDir != "" && startupProfileDefaultJournalID != "" {
		journal, exists, err := ReadProfileSwitchJournal(stateDir)
		if err != nil {
			return fmt.Errorf("read pending startup profile-default operation before role publication: %w", err)
		}
		if !exists || journal.ID != startupProfileDefaultJournalID || journal.Intent != ProfileSwitchIntentSetProfileDefault {
			return fmt.Errorf("pending startup profile-default journal changed before role publication")
		}
		// CompleteStartupProfileDefault owns the one-shot Leshy reload and
		// post-reload route proof. A role activation must not launch a generic
		// ResyncLeshy while that transaction's permit is scoped to its journal.
		return nil
	}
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
	if startupIdentity != nil {
		// Ordinary startup validation can inherit a checkpointed park from the
		// previous Core process. Validation and Leshy publication do not restore
		// its selected route; re-apply the registered destination before asking
		// ObserveRestoration to prove that the exact route wins and retire the
		// park. validationInFlight owns this path, so a managed recovery
		// reservation cannot run a duplicate restore concurrently.
		m.mu.Lock()
		identityCurrent := m.startupValidationIdentityCurrentLocked(name, *startupIdentity)
		m.mu.Unlock()
		if !identityCurrent {
			return fmt.Errorf("%w: startup validation identity changed before selected-route restore", core.ErrValidationPending)
		}
		if err := driver.RestoreSelected(ctx, name); err != nil {
			return fmt.Errorf("restore selected routes for %q: %w", name, err)
		}
	}
	if err := driver.ObserveRestoration(ctx, name); err != nil {
		return fmt.Errorf("restore selected routes for %q: %w", name, err)
	}
	finishRecovery()
	return nil
}

// startupValidationIdentityCurrentLocked verifies both the ordinary
// validation owner and the exact runtime generation before inherited selected
// routes are restored. The caller must hold m.mu.
func (m *Manager) startupValidationIdentityCurrentLocked(name string, identity startupValidationIdentity) bool {
	current, exists := m.roles[name]
	if !exists || current.process != identity.process || !current.enabled || !current.validationInFlight ||
		current.recoveryInFlight || current.recoveryReservation != nil || m.underlay.Epoch != identity.underlayEpoch {
		return false
	}
	productRole, ok := m.product.Role(name)
	return ok && productRole.Operation == identity.operation &&
		productRole.ToadGeneration == identity.toadGeneration &&
		productRole.Toad.RouteReady && productRole.Validation.Healthy &&
		productRole.ValidatedEpoch == identity.underlayEpoch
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
	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("unknown Toad %q", name)
	}
	process := r.process
	m.mu.Unlock()
	return m.validateRoleForProcess(ctx, name, process)
}

// validateRoleForProcess binds both the request and its result to the process
// that scheduled validation. A replacement cannot inherit an old worker or
// have that worker accidentally validate whichever process occupies the role
// slot later.
func (m *Manager) validateRoleForProcess(ctx context.Context, name string, process Process) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var deferredAttempt *deferredValidationAttempt
	if value := ctx.Value(deferredValidationAttemptContextKey{}); value != nil {
		attempt, ok := value.(deferredValidationAttempt)
		if !ok || attempt.role != name || attempt.reservation == nil || attempt.attempt == 0 ||
			!m.managedRecoveryAttemptCurrent(name, attempt.reservation, attempt.attempt) ||
			!m.managedRecoveryIdentityCurrent(name, attempt.reservation) {
			return fmt.Errorf("validation context for Toad %q is stale", name)
		}
		deferredAttempt = &attempt
	}
	m.mu.Lock()
	r, roleOK := m.roles[name]
	if !roleOK {
		m.mu.Unlock()
		return fmt.Errorf("unknown Toad %q", name)
	}
	if r.process != process {
		m.mu.Unlock()
		return errRoleProcessChanged
	}
	socket := r.controlSocket
	token, ok := m.product.BeginValidation(name)
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("Toad %q is not eligible for current-epoch validation", name)
	}

	if process == nil || socket == "" {
		err := fmt.Errorf("Toad %q has no live control socket", name)
		_ = m.completeValidationForProcess(name, process, token, toadctl.ValidationResult{Healthy: false, State: "failed", Reason: err.Error()})
		return err
	}

	response, err := (toadctl.Client{Socket: socket}).Call(ctx, toadctl.Request{
		Version:    toadctl.ProtocolVersion,
		Method:     "Validate",
		Generation: token.ToadGeneration,
	})
	if err != nil {
		err = fmt.Errorf("validate Toad %q: %w", name, err)
		_ = m.completeValidationForProcess(name, process, token, toadctl.ValidationResult{Healthy: false, State: "failed", Reason: err.Error()})
		return err
	}
	if !response.OK {
		var err error
		if response.Error != nil {
			err = response.Error
		} else {
			err = fmt.Errorf("validate Toad %q failed", name)
		}
		_ = m.completeValidationForProcess(name, process, token, toadctl.ValidationResult{Healthy: false, State: "failed", Reason: err.Error()})
		return err
	}
	if response.Snapshot != nil {
		live, _ := m.observeToadSnapshotForProcess(name, process, *response.Snapshot)
		if !live {
			return errRoleProcessChanged
		}
	}
	if response.Validation == nil {
		err := fmt.Errorf("validate Toad %q returned no validation result", name)
		_ = m.completeValidationForProcess(name, process, token, toadctl.ValidationResult{Healthy: false, State: "failed", Reason: err.Error()})
		return err
	}
	result := *response.Validation
	if !result.Healthy {
		if !m.completePendingValidationForProcess(name, process, token, result) {
			if !m.roleProcessCurrent(name, process) {
				return errRoleProcessChanged
			}
			return fmt.Errorf("validation result for Toad %q became stale", name)
		}
		return fmt.Errorf("%w: Toad %q is not healthy: %s", core.ErrValidationPending, name, result.Reason)
	}
	completed := false
	if deferredAttempt != nil {
		completed = m.completeDeferredValidationForProcess(name, process, token, result, *deferredAttempt)
	} else {
		completed = m.completeValidationForProcess(name, process, token, result)
	}
	if !completed {
		if !m.roleProcessCurrent(name, process) {
			return errRoleProcessChanged
		}
		return fmt.Errorf("validation result for Toad %q became stale", name)
	}
	return nil
}

func (m *Manager) roleProcessCurrent(name string, process Process) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	current, ok := m.roles[name]
	return ok && current.process == process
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

func (m *Manager) completeDeferredValidationForProcess(name string, p Process, token core.ValidationToken, result toadctl.ValidationResult, attempt deferredValidationAttempt) bool {
	if !m.managedRecoveryAttemptCurrent(name, attempt.reservation, attempt.attempt) ||
		!m.managedRecoveryIdentityCurrent(name, attempt.reservation) {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	currentRole, ok := m.roles[name]
	if !ok || currentRole.process != p || currentRole.recoveryReservation != attempt.reservation ||
		!currentRole.recoveryInFlight || attempt.reservation.attemptRevision != attempt.attempt {
		return false
	}
	return m.product.CompleteValidationDeferredReady(token, result)
}

func (m *Manager) wait(name string, p Process) {
	m.mu.Lock()
	current, exists := m.roles[name]
	enabled := exists && current != nil && current.enabled
	productRole, productOK := m.product.Role(name)
	m.mu.Unlock()
	processPID := recoveryProcessPID(p)
	if !productOK {
		productRole = core.RoleRuntime{}
	}
	recoveryTrace("process-wait-start role=%q pid=%d generation=%d operation=%d role_exists=%t enabled=%t", name, processPID, productRole.ToadGeneration, productRole.Operation, exists, enabled)
	err := p.Wait()
	recoveryTrace("process-wait-end role=%q pid=%d generation=%d operation=%d error=%v", name, processPID, productRole.ToadGeneration, productRole.Operation, err)
	m.noteManagedProcessExit(name, p)
	m.policyMu.Lock()
	if m.handleManagedProcessExit(name, p, err) {
		m.policyMu.Unlock()
		return
	}
	m.mu.Lock()
	r, ok := m.roles[name]
	if !ok || r.process != p {
		m.mu.Unlock()
		m.policyMu.Unlock()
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
		m.policyMu.Unlock()
		go m.retryAfter(name, delay)
		return
	}
	m.bumpLocked()
	m.mu.Unlock()
	m.policyMu.Unlock()
}

// bindManagedProcessExitFence associates selected-route admission with one
// concrete process lifetime. It runs before wait starts for a newly launched
// Toad and also repairs the association for already-running fixture/startup
// processes.
func (m *Manager) bindManagedProcessExitFence(name string, p Process) {
	if p == nil {
		return
	}
	m.mu.Lock()
	current, exists := m.roles[name]
	if !exists || current.process != p {
		m.mu.Unlock()
		return
	}
	fence := current.processExitFence
	if fence == nil || fence.process != p {
		fence = &managedProcessExitFence{process: p}
		current.processExitFence = fence
		m.roles[name] = current
	}
	routes := m.selectedRoutes
	managed := m.managedSelectedRoles[name]
	m.mu.Unlock()
	if managed && routes != nil {
		routes.setProcessExitFence(name, fence)
	}
}

// noteManagedProcessExit is deliberately called immediately after Process.Wait
// and before policyMu. It only marks the exact process lifetime; reservation
// and journal transitions remain serialized by handleManagedProcessExit.
func (m *Manager) noteManagedProcessExit(name string, p Process) {
	if p == nil {
		return
	}
	m.mu.Lock()
	current, exists := m.roles[name]
	if !exists || current.process != p {
		m.mu.Unlock()
		return
	}
	fence := current.processExitFence
	if fence == nil || fence.process != p {
		fence = &managedProcessExitFence{process: p}
		current.processExitFence = fence
		m.roles[name] = current
	}
	routes := m.selectedRoutes
	managed := m.managedSelectedRoles[name]
	m.mu.Unlock()
	if managed && routes != nil {
		routes.setProcessExitFence(name, fence)
	}
	fence.exited.Store(true)
}

// handleManagedProcessExit owns unexpected exits for managed roles whose
// selected-route registry still contains live ownership. It is called with
// policyMu held so RetryRole and policy mutations cannot observe process=nil
// before the recovery token has taken ownership of the frozen route set.
func (m *Manager) handleManagedProcessExit(name string, p Process, exitErr error) bool {
	m.mu.Lock()
	current, exists := m.roles[name]
	if !exists || current.process != p {
		m.mu.Unlock()
		return true
	}
	reservation := current.recoveryReservation
	if reservation != nil {
		productRole, productOK := m.product.Role(name)
		expectedIdentity := reservation.currentIdentity()
		confirmedExit := productOK && current.processExitFence != nil && current.processExitFence.exitedFor(p) &&
			reservation.expectedProcess == p && !reservation.replacementAllowed &&
			productRole.ToadGeneration == expectedIdentity.ToadGeneration &&
			productRole.Operation == reservation.identity.Operation && current.enabled && !current.removalPending &&
			!m.shuttingDown && !m.suspended && m.managedSelectedRoles[name] &&
			m.managedActivationID == reservation.identity.ActivationID &&
			m.modeGeneration == reservation.identity.ModeGeneration
		if !confirmedExit {
			m.mu.Unlock()
			cause := fmt.Errorf("exiting Toad does not match the current managed recovery identity")
			m.selectedRoutes.requireFreshRecoveryProof(name, reservation, cause.Error())
			m.finishUnexpectedManagedExit(name, p, reservation, exitErr, cause)
			m.releaseManagedRecoveryReservation(name, reservation, cause.Error())
			return true
		}
		current.process = nil
		current.validationPendingEpoch = 0
		current.lastError = processExitReason(exitErr)
		delete(m.restartHandoffPending, name)
		reservation.pendingAction = core.ActionRestartToad
		reservation.processExitRevision = reservation.attemptRevision
		reservation.processExitToadGeneration = productRole.ToadGeneration
		reservation.processExitProcess = p
		reservation.expectedProcess = nil
		reservation.handoffPending = false
		reservation.retryPending = false
		startRecovery := !current.recoveryInFlight
		if startRecovery {
			// The previous worker is already finished (or only a timer/handoff
			// was pending), so this same token may now own the restart attempt.
			reservation.processExitQuiesceProof = managedProcessExitQuiesceProofState{
				process:        reservation.processExitProcess,
				sourceRevision: reservation.processExitRevision,
				toadGeneration: reservation.processExitToadGeneration,
			}
			reservation.action = core.ActionRestartToad
			reservation.pendingAction = ""
			reservation.processExitRevision = 0
			reservation.processExitToadGeneration = 0
			reservation.processExitProcess = nil
			reservation.attemptRevision++
			current.recoveryInFlight = true
		}
		attempt := reservation.attemptRevision
		m.roles[name] = current
		m.bumpLocked()
		m.mu.Unlock()
		if productOK && current.enabled {
			_ = m.product.SetRecovery(name, productRole.Recovery, core.RoleRecovering,
				"managed Toad exited unexpectedly: "+processExitReason(exitErr))
		}
		if startRecovery {
			m.product.SetRetrySchedule(name, time.Time{})
			go m.recoverManagedProcessExit(m.recoveryDriver, name, reservation, attempt)
		}
		return true
	}
	if m.managedSelectedRoles[name] && (current.recoveryInFlight || m.recoveryRetryPending[name] || m.restartHandoffPending[name]) {
		current.process = nil
		current.validationPendingEpoch = 0
		current.lastError = processExitReason(exitErr)
		delete(m.restartHandoffPending, name)
		m.roles[name] = current
		productRole, productOK := m.product.Role(name)
		m.bumpLocked()
		m.mu.Unlock()
		if productOK && current.enabled {
			_ = m.product.SetRecovery(name, productRole.Recovery, core.RoleRecovering,
				"managed Toad exited during an existing recovery transaction")
		}
		return true
	}
	if !m.autoRecovery || !current.enabled || m.shuttingDown || m.suspended || current.recoveryInFlight ||
		!m.managedSelectedRoles[name] || m.selectedRoutes == nil {
		m.mu.Unlock()
		return false
	}
	productRole, productOK := m.product.Role(name)
	driver := m.recoveryDriver
	sourceIfIndex := current.observed.Interface.IfIndex
	identity := managedRecoveryIdentity{
		Role:           name,
		ActivationID:   m.managedActivationID,
		ModeGeneration: m.modeGeneration,
		ToadGeneration: productRole.ToadGeneration,
		Operation:      productRole.Operation,
		UnderlayEpoch:  m.underlay.Epoch,
	}
	if !productOK || current.profileWarmupID != "" || current.removalPending {
		m.mu.Unlock()
		return false
	}
	m.mu.Unlock()

	identity.SelectedRouteGeneration = m.selectedRoutes.currentGeneration(name)
	reservation = &managedRecoveryReservation{
		identity:            identity,
		expectedIdentity:    identity,
		expectedIdentitySet: true,
		action:              core.ActionRestartToad,
		attemptRevision:     1,
		sourceProcess:       p,
		expectedProcess:     nil,
	}
	reservation.processExitQuiesceProof = managedProcessExitQuiesceProofState{
		process:        p,
		toadGeneration: identity.ToadGeneration,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	owned, generation, attempted, err := m.selectedRoutes.reserveProcessExitFreeze(ctx, name, reservation)
	cancel()
	if !attempted {
		return false
	}
	if err == nil {
		reservation.sourceRoutes = append([]routing.SelectedRoute(nil), owned...)
		if generation != identity.SelectedRouteGeneration || identity.ActivationID == "" ||
			identity.ModeGeneration == 0 || identity.ToadGeneration == 0 || identity.Operation == 0 || identity.UnderlayEpoch == 0 {
			err = fmt.Errorf("managed recovery identity is incomplete or changed before Toad exit recovery")
		}
		if driver == nil {
			err = fmt.Errorf("managed recovery driver is unavailable after unexpected Toad exit")
		}
		for _, route := range owned {
			ownedIfIndex := 0
			ownedPresent := route.Owned != nil
			if ownedPresent {
				ownedIfIndex = route.Owned.IfIndex
			}
			if route.RouteGeneration != identity.SelectedRouteGeneration || route.ToadGeneration != identity.ToadGeneration ||
				!ownedPresent || ownedIfIndex <= 0 || (sourceIfIndex > 0 && ownedIfIndex != sourceIfIndex) {
				expectedIfIndex := "positive"
				if sourceIfIndex > 0 {
					expectedIfIndex = fmt.Sprintf("%d", sourceIfIndex)
				}
				err = fmt.Errorf("selected route %s has no exact ownership for the exiting Toad generation: route_generation expected=%d actual=%d; toad_generation expected=%d actual=%d; owned_ifindex expected=%s actual=%d present=%t",
					route.Prefix, identity.SelectedRouteGeneration, route.RouteGeneration,
					identity.ToadGeneration, route.ToadGeneration, expectedIfIndex, ownedIfIndex, ownedPresent)
				break
			}
		}
	}
	if err != nil {
		if m.selectedRoutes.ownsRecoveryReservation(name, reservation) {
			m.selectedRoutes.requireFreshRecoveryProof(name, reservation, err.Error())
		}
		m.finishUnexpectedManagedExit(name, p, nil, exitErr, err)
		return true
	}

	currentRouteGeneration := m.selectedRoutes.currentGeneration(name)
	m.mu.Lock()
	current, exists = m.roles[name]
	productRole, productOK = m.product.Role(name)
	identityStillCurrent := exists && productOK && current.process == p && current.enabled &&
		current.processExitFence != nil && current.processExitFence.exitedFor(p) &&
		current.recoveryReservation == nil && !current.recoveryInFlight &&
		m.managedSelectedRoles[name] && m.managedActivationID == identity.ActivationID &&
		m.modeGeneration == identity.ModeGeneration && m.underlay.Epoch == identity.UnderlayEpoch &&
		productRole.ToadGeneration == identity.ToadGeneration && productRole.Operation == identity.Operation &&
		currentRouteGeneration == identity.SelectedRouteGeneration
	if !identityStillCurrent {
		m.mu.Unlock()
		m.selectedRoutes.requireFreshRecoveryProof(name, reservation, "managed recovery identity changed before reservation")
		m.finishUnexpectedManagedExit(name, p, nil, exitErr, fmt.Errorf("managed recovery identity changed before reservation"))
		return true
	}
	current.process = nil
	current.validationPendingEpoch = 0
	current.lastError = processExitReason(exitErr)
	current.recoveryInFlight = true
	current.recoveryReservation = reservation
	delete(m.restartHandoffPending, name)
	m.roles[name] = current
	attempt := reservation.attemptRevision
	m.bumpLocked()
	m.mu.Unlock()

	if !m.product.SetRecovery(name, productRole.Recovery, core.RoleRecovering, "unexpected managed Toad exit") {
		cause := fmt.Errorf("managed recovery state changed before restart")
		m.finishUnexpectedManagedExit(name, p, reservation, exitErr, cause)
		m.releaseManagedRecoveryReservation(name, reservation, cause.Error())
		return true
	}
	m.product.SetRetrySchedule(name, time.Time{})
	go m.recoverManagedProcessExit(driver, name, reservation, attempt)
	return true
}

func processExitReason(err error) string {
	if err == nil {
		return "Toad exited unexpectedly"
	}
	return err.Error()
}

// finishUnexpectedManagedExit leaves the role unpublished and selected-route
// admission closed when exact ownership could not be transferred to recovery.
func (m *Manager) finishUnexpectedManagedExit(name string, p Process, reservation *managedRecoveryReservation, exitErr, cause error) {
	m.mu.Lock()
	current, exists := m.roles[name]
	ownsRole := exists && (current.process == p || (reservation != nil && current.recoveryReservation == reservation))
	if ownsRole {
		current.process = nil
		current.validationPendingEpoch = 0
		current.recoveryInFlight = false
		current.lastError = cause.Error()
		if reservation == nil || current.recoveryReservation == reservation {
			current.recoveryReservation = nil
		}
		delete(m.restartHandoffPending, name)
		m.roles[name] = current
		m.bumpLocked()
	}
	productRole, productOK := m.product.Role(name)
	m.mu.Unlock()
	if productOK && exists && current.enabled {
		_ = m.product.SetRecovery(name, productRole.Recovery, core.RoleRecovering,
			"managed Toad exited unexpectedly: "+processExitReason(exitErr)+"; recovery blocked: "+cause.Error())
	}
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

func (m *Manager) recoveryUnderlayEpochCurrent(epoch uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.underlay.Epoch == epoch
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
	type failedRecoveryRetry struct {
		name      string
		operation uint64
	}
	var failedRetries []failedRecoveryRetry

	m.mu.Lock()
	previousEpoch := m.underlay.Epoch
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
		recoveryTrace("underlay-change previous_epoch=%d epoch=%d reason=%q observed_at=%s ipv4=%+v ipv6=%+v", previousEpoch, merged.Epoch, reason, merged.ObservedAt.UTC().Format(time.RFC3339Nano), merged.IPv4, merged.IPv6)
		for name, current := range m.roles {
			// A material epoch is a new bounded recovery identity. A prior
			// failure threshold must not suppress the one retry owned by this
			// newest path.
			delete(m.failureStreak, name)
			delete(m.failureIdentity, name)
			current.validationPendingEpoch = 0
			if current.enabled && merged.Epoch > current.recoveryPendingEpoch {
				// Preserve the latest material epoch independently of current product
				// state, process lifetime or recovery ownership. The underlay scheduler
				// starts or advances the one per-role recovery when a usable path exists.
				current.recoveryPendingEpoch = merged.Epoch
			}
			// A hard recovery failure remains Failed until a new material
			// underlay arrives. Claim that retry here, under the same lock used
			// by scheduleCurrentValidations, so the two asynchronous paths cannot
			// race past a Failed role and lose the only retry for this epoch.
			usableUnderlay := merged.IPv4 != nil || merged.IPv6 != nil
			failedRecovery := m.autoRecovery && m.recoveryDriver != nil && !m.suspended &&
				usableUnderlay && current.enabled && current.process != nil &&
				!current.validationInFlight && !current.recoveryInFlight &&
				current.recoveryReservation == nil && current.profileWarmupID == "" &&
				!m.restartHandoffPending[name] &&
				!(m.roleConfigUpdate.Active && m.roleConfigUpdate.Role == name)
			if failedRecovery {
				productRole, productOK := m.product.Role(name)
				failedRecovery = productOK && productRole.Desired &&
					productRole.State == core.RoleFailed && productRole.Recovery.Step != "" &&
					productRole.Recovery.Operation == productRole.Operation &&
					productRole.Recovery.Epoch < merged.Epoch
				if failedRecovery && m.product.MarkRecovering(name, "retrying recovery after a new underlay epoch") {
					current.recoveryInFlight = true
					failedRetries = append(failedRetries, failedRecoveryRetry{name: name, operation: productRole.Operation})
				}
			}
			m.roles[name] = current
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
	if autoRecovery && driver != nil && change.Resume && (change.Snapshot.IPv4 != nil || change.Snapshot.IPv6 != nil) {
		go m.retryPendingManagedProcessExitReservations(change.Snapshot.Epoch)
	}
	if suspended {
		return
	}
	go m.scheduleCurrentValidations()
	if autoRecovery && driver != nil && materialChanged && (change.Snapshot.IPv4 != nil || change.Snapshot.IPv6 != nil) {
		for _, retry := range failedRetries {
			go m.recoverRole(driver, retry.name, retry.operation, change.Snapshot.Epoch)
		}
		go m.retryPendingStarts()
		go m.recoverStaleRoles(driver, change.Snapshot.Epoch)
		go m.retryPendingManagedProcessExitReservations(change.Snapshot.Epoch)
	}
}

func (m *Manager) retryPendingManagedProcessExitReservations(epoch uint64) {
	type candidate struct {
		role        string
		reservation *managedRecoveryReservation
		attempt     uint64
	}
	m.mu.Lock()
	if m.suspended || m.underlay.Epoch != epoch {
		m.mu.Unlock()
		return
	}
	candidates := make([]candidate, 0, len(m.roles))
	for name, current := range m.roles {
		reservation := current.recoveryReservation
		if !current.enabled || current.process != nil || current.recoveryInFlight || reservation == nil ||
			reservation.action != core.ActionRestartToad || reservation.currentIdentity().UnderlayEpoch >= epoch {
			continue
		}
		candidates = append(candidates, candidate{role: name, reservation: reservation, attempt: reservation.attemptRevision})
	}
	m.mu.Unlock()
	for _, candidate := range candidates {
		m.resumeManagedRecoveryAfterExit(candidate.role, candidate.reservation, candidate.attempt)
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
		productRole, productOK := m.product.Role(name)
		processPID := recoveryProcessPID(r.process)
		reservation := "none"
		reservationAttempt := uint64(0)
		if r.recoveryReservation != nil {
			reservation = fmt.Sprintf("%p", r.recoveryReservation)
			reservationAttempt = r.recoveryReservation.attemptRevision
		}
		skip := ""
		switch {
		case !r.enabled:
			skip = "disabled"
		case r.process == nil:
			skip = "process-nil"
		case r.recoveryInFlight:
			skip = "recovery-in-flight"
		case r.recoveryReservation != nil:
			skip = "reservation-owned"
		case !productOK:
			skip = "product-role-missing"
		case productRole.State != core.RoleRecovering:
			skip = "role-not-recovering"
		}
		recoveryTrace("recover-stale candidate role=%q event_epoch=%d skip=%q enabled=%t state=%q process_pid=%d toad_generation=%d operation=%d recovery_in_flight=%t reservation=%s reservation_attempt=%d pending_epoch=%d", name, epoch, skip, r.enabled, productRole.State, processPID, productRole.ToadGeneration, productRole.Operation, r.recoveryInFlight, reservation, reservationAttempt, r.recoveryPendingEpoch)
		if skip == "" {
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
	if m.selectedRoutes != nil {
		quarantined, proofRequired, _, owner := m.selectedRoutes.recoveryStatus(role)
		if quarantined || proofRequired || owner != nil {
			return false
		}
	}
	m.mu.Lock()
	current, ok := m.roles[role]
	if !ok || !current.enabled || current.process == nil || m.recoveryDriver == nil || current.recoveryInFlight || current.recoveryReservation != nil {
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

func (m *Manager) managedRecoveryIdentityCurrent(role string, reservation *managedRecoveryReservation) bool {
	if reservation == nil {
		return false
	}
	identity, err := m.currentManagedRecoveryIdentity(role)
	if err != nil || identity != reservation.currentIdentity() {
		return false
	}
	m.mu.Lock()
	current, exists := m.roles[role]
	owned := exists && current.enabled && current.process != nil && current.process == reservation.expectedProcess &&
		current.recoveryReservation == reservation
	m.mu.Unlock()
	return owned && m.selectedRoutes.ownsRecoveryFreeze(role, reservation)
}

func (m *Manager) managedRecoveryAttemptCurrent(role string, reservation *managedRecoveryReservation, attempt uint64) bool {
	if reservation == nil || attempt == 0 || m.selectedRoutes == nil {
		return false
	}
	m.mu.Lock()
	current, exists := m.roles[role]
	productRole, productOK := m.product.Role(role)
	expected := reservation.currentIdentity()
	action := reservation.action
	owned := exists && productOK && (action == core.ActionValidate || action == core.ActionRestartToad) &&
		reservation.attemptRevision == attempt && reservation.pendingAction == "" &&
		reservation.processExitRevision == 0 && current.recoveryInFlight && !reservation.retryPending &&
		current.enabled && !current.removalPending && !m.shuttingDown && !m.suspended &&
		current.recoveryReservation == reservation && current.process == reservation.expectedProcess &&
		(action != core.ActionValidate || current.process != nil) &&
		m.managedSelectedRoles[role] && m.managedActivationID == reservation.identity.ActivationID &&
		m.modeGeneration == reservation.identity.ModeGeneration && m.underlay.Epoch == expected.UnderlayEpoch &&
		productRole.Operation == reservation.identity.Operation && productRole.ToadGeneration == expected.ToadGeneration
	m.mu.Unlock()
	return owned && m.selectedRoutes.ownsRecoveryReservation(role, reservation)
}

func (m *Manager) managedProcessExitRecoveryCurrent(role string, reservation *managedRecoveryReservation, attempt uint64) bool {
	if !m.managedRecoveryAttemptCurrent(role, reservation, attempt) {
		return false
	}
	m.mu.Lock()
	current, exists := m.roles[role]
	pendingExit := reservation.processExitRevision != 0 || reservation.pendingAction != "" ||
		reservation.processExitProcess != nil || reservation.processExitToadGeneration != 0
	valid := exists && current.recoveryReservation == reservation && reservation.action == core.ActionRestartToad && !pendingExit
	m.mu.Unlock()
	return valid
}

// preserveManagedRecoveryForProcessExit leaves the existing route reservation
// owned when a Wait result invalidates the process proof at finalization. The
// current worker stops, then the serialized exit handler or its deferred
// handoff advances the same reservation to ActionRestartToad.
func (m *Manager) preserveManagedRecoveryForProcessExit(role string, reservation *managedRecoveryReservation, attempt uint64) bool {
	if reservation == nil || attempt == 0 {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	current, exists := m.roles[role]
	if !exists || current.recoveryReservation != reservation {
		return false
	}
	exited := current.processExitFence != nil && current.processExitFence.exitedFor(reservation.expectedProcess)
	pending := reservation.attemptRevision == attempt && reservation.processExitRevision == attempt &&
		reservation.pendingAction == core.ActionRestartToad
	if !exited && !pending {
		return false
	}
	current.recoveryInFlight = false
	m.roles[role] = current
	m.bumpLocked()
	return true
}

func (m *Manager) abandonManagedRecoveryAttempt(role string, reservation *managedRecoveryReservation, attempt uint64, reason string) {
	m.policyMu.Lock()
	m.mu.Lock()
	current, exists := m.roles[role]
	stillCurrent := exists && current.recoveryReservation == reservation && reservation.attemptRevision == attempt
	pendingExit := stillCurrent && reservation.processExitRevision == attempt && reservation.pendingAction == core.ActionRestartToad
	expected := reservation.currentIdentity()
	productRole, productOK := m.product.Role(role)
	preserveForNewUnderlay := stillCurrent && !pendingExit && current.process == nil && reservation.action == core.ActionRestartToad &&
		current.enabled && !current.removalPending && !m.shuttingDown && productOK && productRole.Desired &&
		productRole.Operation == reservation.identity.Operation && m.managedSelectedRoles[role] &&
		m.managedActivationID == reservation.identity.ActivationID && m.modeGeneration == reservation.identity.ModeGeneration &&
		m.underlay.Epoch > expected.UnderlayEpoch
	if preserveForNewUnderlay {
		current.recoveryInFlight = false
		current.recoveryPendingEpoch = m.underlay.Epoch
		reservation.retryPending = false
		m.roles[role] = current
		m.bumpLocked()
	}
	m.mu.Unlock()
	if stillCurrent && !pendingExit && !preserveForNewUnderlay {
		m.releaseManagedRecoveryReservation(role, reservation, reason)
	}
	m.policyMu.Unlock()
}

func (m *Manager) resumeManagedRecoveryAfterExit(role string, reservation *managedRecoveryReservation, attempt uint64) {
	m.policyMu.Lock()
	m.mu.Lock()
	current, exists := m.roles[role]
	productRole, productOK := m.product.Role(role)
	expected := reservation.currentIdentity()
	pendingExit := exists && current.recoveryReservation == reservation && reservation.attemptRevision == attempt &&
		reservation.processExitRevision == attempt && reservation.processExitProcess != nil &&
		reservation.processExitToadGeneration == expected.ToadGeneration &&
		reservation.pendingAction == core.ActionRestartToad && current.process == nil && reservation.expectedProcess == nil &&
		!reservation.replacementAllowed && current.processExitFence != nil &&
		current.processExitFence.exitedFor(reservation.processExitProcess) &&
		current.enabled && !current.removalPending && !m.shuttingDown && productOK && productRole.Desired &&
		m.managedSelectedRoles[role] && m.managedActivationID == reservation.identity.ActivationID &&
		m.modeGeneration == reservation.identity.ModeGeneration &&
		productRole.Operation == reservation.identity.Operation && productRole.ToadGeneration == expected.ToadGeneration
	waiting := exists && current.recoveryReservation == reservation && reservation.attemptRevision == attempt &&
		reservation.action == core.ActionRestartToad && reservation.processExitRevision == 0 && reservation.pendingAction == "" &&
		current.process == nil && reservation.expectedProcess == nil && current.enabled && !current.removalPending &&
		!m.shuttingDown && productOK && productRole.Desired && m.managedSelectedRoles[role] &&
		m.managedActivationID == reservation.identity.ActivationID && m.modeGeneration == reservation.identity.ModeGeneration &&
		productRole.Operation == reservation.identity.Operation && productRole.ToadGeneration == expected.ToadGeneration
	latest := m.underlay
	newEpochPending := waiting && latest.Epoch > expected.UnderlayEpoch
	usableUnderlay := latest.IPv4 != nil || latest.IPv6 != nil
	shouldResume := pendingExit || newEpochPending
	ownsReservation := shouldResume && m.selectedRoutes != nil
	m.mu.Unlock()
	if !shouldResume {
		m.policyMu.Unlock()
		return
	}
	if !ownsReservation || !m.selectedRoutes.ownsRecoveryReservation(role, reservation) {
		if pendingExit || newEpochPending {
			m.releaseManagedRecoveryReservation(role, reservation, "fresh selected-route proof required")
		}
		m.policyMu.Unlock()
		return
	}

	m.mu.Lock()
	current, exists = m.roles[role]
	productRole, productOK = m.product.Role(role)
	expected = reservation.currentIdentity()
	stable := exists && productOK && current.recoveryReservation == reservation && reservation.attemptRevision == attempt &&
		(reservation.action == core.ActionRestartToad || pendingExit) && current.process == nil && reservation.expectedProcess == nil &&
		current.enabled && !current.removalPending && !m.shuttingDown && productRole.Desired &&
		m.managedSelectedRoles[role] && m.managedActivationID == reservation.identity.ActivationID &&
		m.modeGeneration == reservation.identity.ModeGeneration && productRole.Operation == reservation.identity.Operation &&
		productRole.ToadGeneration == expected.ToadGeneration && m.underlay.Epoch >= expected.UnderlayEpoch &&
		(reservation.processExitRevision == 0 || reservation.processExitRevision == attempt)
	var nextAttempt uint64
	driver := m.recoveryDriver
	if stable && (!usableUnderlay || m.suspended) {
		current.recoveryInFlight = false
		current.recoveryPendingEpoch = max(current.recoveryPendingEpoch, latest.Epoch)
		reservation.action = core.ActionRestartToad
		if !pendingExit {
			reservation.pendingAction = ""
			reservation.processExitRevision = 0
			reservation.processExitToadGeneration = 0
			reservation.processExitProcess = nil
		}
		reservation.handoffPending = false
		reservation.retryPending = false
		m.roles[role] = current
		m.bumpLocked()
	} else if stable && driver != nil {
		expected.UnderlayEpoch = latest.Epoch
		reservation.identityMu.Lock()
		reservation.expectedIdentity = expected
		reservation.expectedIdentitySet = true
		reservation.identityMu.Unlock()
		reservation.action = core.ActionRestartToad
		if pendingExit {
			reservation.processExitQuiesceProof = managedProcessExitQuiesceProofState{
				process:        reservation.processExitProcess,
				sourceRevision: reservation.processExitRevision,
				toadGeneration: reservation.processExitToadGeneration,
			}
		}
		reservation.pendingAction = ""
		reservation.processExitRevision = 0
		reservation.processExitToadGeneration = 0
		reservation.processExitProcess = nil
		reservation.handoffPending = false
		reservation.retryPending = false
		reservation.attemptRevision++
		nextAttempt = reservation.attemptRevision
		current.recoveryInFlight = true
		current.recoveryPendingEpoch = max(current.recoveryPendingEpoch, latest.Epoch)
		current.validationPendingEpoch = 0
		delete(m.restartHandoffPending, role)
		m.roles[role] = current
		m.bumpLocked()
	} else if stable {
		current.recoveryInFlight = false
		m.roles[role] = current
		m.bumpLocked()
	}
	m.mu.Unlock()
	if nextAttempt != 0 {
		_ = m.product.SetRecovery(role, productRole.Recovery, core.RoleRecovering,
			"managed Toad recovery is replaying on the latest underlay under the existing reservation")
		m.product.SetRetrySchedule(role, time.Time{})
		m.policyMu.Unlock()
		go m.recoverManagedProcessExit(driver, role, reservation, nextAttempt)
		return
	}
	if stable && !usableUnderlay {
		_ = m.product.SetRecovery(role, productRole.Recovery, core.RoleRecovering,
			"managed Toad recovery is waiting for a usable underlay; selected-route admission remains closed")
		m.product.SetRetrySchedule(role, time.Time{})
		m.policyMu.Unlock()
		return
	}
	if stable && m.suspended {
		_ = m.product.SetRecovery(role, productRole.Recovery, core.RoleRecovering,
			"managed Toad recovery is waiting for resume validation; selected-route admission remains closed")
		m.product.SetRetrySchedule(role, time.Time{})
		m.policyMu.Unlock()
		return
	}
	if stable && driver == nil {
		m.policyMu.Unlock()
		m.releaseManagedRecoveryReservation(role, reservation, "managed recovery driver is unavailable")
		return
	}
	m.policyMu.Unlock()
}

func (m *Manager) kickManagedRecoveryHandoff(role string, reservation *managedRecoveryReservation) {
	if reservation == nil {
		return
	}
	m.mu.Lock()
	current, exists := m.roles[role]
	process := Process(nil)
	if exists && current.recoveryReservation == reservation && reservation.action == core.ActionRestartToad &&
		reservation.handoffPending && !current.recoveryInFlight && current.enabled && current.stateValid &&
		current.observed.RouteReady && current.validationPendingEpoch != reservation.currentIdentity().UnderlayEpoch &&
		current.process == reservation.expectedProcess {
		process = current.process
	}
	m.mu.Unlock()
	if process != nil {
		m.kickManagedRecoveryReservation(role, process, reservation)
	}
}

func (m *Manager) recoverManagedProcessExit(driver core.RecoveryDriver, name string, reservation *managedRecoveryReservation, attempt uint64) error {
	if driver == nil {
		m.abandonManagedRecoveryAttempt(name, reservation, attempt, "managed recovery driver is unavailable")
		return fmt.Errorf("role %q managed recovery driver is unavailable", name)
	}
	if !m.managedProcessExitRecoveryCurrent(name, reservation, attempt) {
		m.abandonManagedRecoveryAttempt(name, reservation, attempt, "fresh selected-route proof required")
		m.resumeManagedRecoveryAfterExit(name, reservation, attempt)
		return fmt.Errorf("role %q managed process-exit recovery identity became stale before the worker started", name)
	}
	expected := reservation.currentIdentity()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	m.mu.Lock()
	if m.recoveryCancels == nil {
		m.recoveryCancels = make(map[string]context.CancelFunc)
	}
	if m.recoveryCancelOwners == nil {
		m.recoveryCancelOwners = make(map[string]*managedRecoveryReservation)
	}
	m.recoveryCancels[name] = cancel
	m.recoveryCancelOwners[name] = reservation
	m.mu.Unlock()
	defer func() {
		cancel()
		m.mu.Lock()
		if m.recoveryCancelOwners[name] == reservation {
			delete(m.recoveryCancels, name)
			delete(m.recoveryCancelOwners, name)
		}
		m.mu.Unlock()
		m.resumeManagedRecoveryAfterExit(name, reservation, attempt)
		m.kickManagedRecoveryHandoff(name, reservation)
	}()

	cancelled := func() bool { return !m.managedProcessExitRecoveryCurrent(name, reservation, attempt) }
	if proof := m.processExitQuiesceProofForAttempt(name, reservation, attempt); proof.sourceProcess != nil {
		ctx = withManagedProcessExitQuiesceProof(ctx, proof)
	}
	err := (core.Engine{
		Controller:            m.product,
		Driver:                driver,
		Cancelled:             cancelled,
		ManagedSelectedRoutes: m.managedSelected,
	}).RecoverActionDeferredReady(ctx, name, expected.Operation, expected.UnderlayEpoch, core.ActionRestartToad)
	if errors.Is(err, core.ErrRecoveryCancelled) || cancelled() {
		m.abandonManagedRecoveryAttempt(name, reservation, attempt, "fresh selected-route proof required")
		return err
	}
	if errors.Is(err, core.ErrToadRestartPending) || errors.Is(err, core.ErrValidationPending) {
		m.mu.Lock()
		current, exists := m.roles[name]
		readyProcess := Process(nil)
		handoffPending := false
		if exists && current.recoveryReservation == reservation {
			current.recoveryInFlight = false
			if current.process != nil && current.process == reservation.expectedProcess && current.enabled {
				reservation.handoffPending = true
				m.restartHandoffPending[name] = true
				handoffPending = true
				if current.stateValid && current.observed.RouteReady {
					readyProcess = current.process
				}
			} else {
				reservation.handoffPending = false
				delete(m.restartHandoffPending, name)
			}
			m.roles[name] = current
		}
		m.mu.Unlock()
		if productRole, ok := m.product.Role(name); ok {
			_ = m.product.SetRecovery(name, productRole.Recovery, core.RoleRecovering, "waiting for managed Toad replacement validation")
		}
		if readyProcess != nil {
			// The worker defer clears its cancellation owner first, then the
			// handoff helper starts the next revision of this same reservation.
		} else if handoffPending {
			m.watchRestartHandoff(driver, name, reservation.identity.Operation, reservation.currentIdentity().UnderlayEpoch, attempt)
		} else {
			m.scheduleManagedRecoveryRetry(driver, name, reservation)
		}
		return err
	}
	if err != nil {
		m.mu.Lock()
		if current, exists := m.roles[name]; exists && current.recoveryReservation == reservation {
			current.recoveryInFlight = false
			m.roles[name] = current
		}
		m.mu.Unlock()
		if productRole, ok := m.product.Role(name); ok {
			_ = m.product.SetRecovery(name, productRole.Recovery, core.RoleRecovering, "managed Toad restart recovery will retry: "+err.Error())
		}
		m.scheduleManagedRecoveryRetry(driver, name, reservation)
		return err
	}
	return m.finalizeManagedRecovery(ctx, name, reservation, attempt)
}

func (m *Manager) recoverManagedSelectedRetry(driver core.RecoveryDriver, name string, reservation *managedRecoveryReservation, attempt uint64) error {
	if driver == nil {
		m.abandonManagedRecoveryAttempt(name, reservation, attempt, "managed recovery driver is unavailable")
		return fmt.Errorf("role %q managed recovery driver is unavailable", name)
	}
	if !m.managedRecoveryAttemptCurrent(name, reservation, attempt) || !m.managedRecoveryIdentityCurrent(name, reservation) {
		m.resumeManagedRecoveryAfterExit(name, reservation, attempt)
		m.abandonManagedRecoveryAttempt(name, reservation, attempt, "fresh selected-route proof required")
		return fmt.Errorf("role %q selected-route recovery identity became stale before the worker started", name)
	}
	m.mu.Lock()
	action := reservation.action
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	m.mu.Lock()
	if m.recoveryCancels == nil {
		m.recoveryCancels = make(map[string]context.CancelFunc)
	}
	if m.recoveryCancelOwners == nil {
		m.recoveryCancelOwners = make(map[string]*managedRecoveryReservation)
	}
	m.recoveryCancels[name] = cancel
	m.recoveryCancelOwners[name] = reservation
	m.mu.Unlock()
	defer func() {
		cancel()
		m.mu.Lock()
		if m.recoveryCancelOwners[name] == reservation {
			delete(m.recoveryCancels, name)
			delete(m.recoveryCancelOwners, name)
		}
		m.mu.Unlock()
		m.resumeManagedRecoveryAfterExit(name, reservation, attempt)
		m.kickManagedRecoveryHandoff(name, reservation)
	}()
	ctx = context.WithValue(ctx, deferredValidationAttemptContextKey{}, deferredValidationAttempt{
		role: name, reservation: reservation, attempt: attempt,
	})

	cancelled := func() bool {
		return !m.managedRecoveryAttemptCurrent(name, reservation, attempt) ||
			!m.managedRecoveryIdentityCurrent(name, reservation)
	}
	engine := core.Engine{
		Controller:            m.product,
		Driver:                driver,
		Cancelled:             cancelled,
		ManagedSelectedRoutes: m.managedSelected,
	}
	identity := reservation.currentIdentity()
	var err error
	if action == core.ActionRestartToad {
		err = engine.RecoverManagedReplacementDeferredReady(ctx, name, identity.Operation, identity.UnderlayEpoch,
			func(finalizeCtx context.Context, finalizeRole string) error {
				if finalizeRole != name {
					return fmt.Errorf("managed replacement finalizer role changed from %q to %q", name, finalizeRole)
				}
				return m.finalizeManagedRecovery(finalizeCtx, name, reservation, attempt)
			})
		if err == nil {
			// The explicit final UnfreezeSelected step already committed Ready,
			// route generation and admission through finalizeManagedRecovery.
			return nil
		}
	} else {
		err = engine.RecoverActionDeferredReady(ctx, name, identity.Operation, identity.UnderlayEpoch, core.ActionValidate)
	}
	if errors.Is(err, core.ErrRecoveryCancelled) || cancelled() {
		m.abandonManagedRecoveryAttempt(name, reservation, attempt, "fresh selected-route proof required")
		return err
	}
	if errors.Is(err, parking.ErrRoutesStillParked) {
		m.mu.Lock()
		if current, exists := m.roles[name]; exists && current.recoveryReservation == reservation {
			current.recoveryInFlight = false
			m.roles[name] = current
		}
		m.mu.Unlock()
		m.scheduleManagedRecoveryRetry(driver, name, reservation)
		return err
	}
	if errors.Is(err, core.ErrValidationPending) {
		m.mu.Lock()
		watchHandoff := false
		if current, exists := m.roles[name]; exists && current.recoveryReservation == reservation {
			current.recoveryInFlight = false
			current.validationPendingEpoch = reservation.currentIdentity().UnderlayEpoch
			if reservation.action == core.ActionRestartToad && current.process != nil &&
				current.process == reservation.expectedProcess && current.enabled {
				reservation.handoffPending = true
				m.restartHandoffPending[name] = true
				watchHandoff = true
			}
			m.roles[name] = current
		}
		m.mu.Unlock()
		if watchHandoff {
			m.watchRestartHandoff(driver, name, reservation.identity.Operation, reservation.currentIdentity().UnderlayEpoch, attempt)
		}
		return err
	}
	if err != nil {
		m.failManagedRecoveryProof(name, reservation, err)
		return err
	}

	return m.finalizeManagedRecovery(ctx, name, reservation, attempt)
}

func (m *Manager) finalizeManagedRecovery(ctx context.Context, name string, reservation *managedRecoveryReservation, attempt uint64) error {
	m.policyMu.Lock()
	if m.preserveManagedRecoveryForProcessExit(name, reservation, attempt) {
		m.policyMu.Unlock()
		return errManagedProcessExitObserved
	}
	if !m.managedRecoveryAttemptCurrent(name, reservation, attempt) || !m.managedRecoveryIdentityCurrent(name, reservation) {
		m.policyMu.Unlock()
		m.releaseManagedRecoveryReservation(name, reservation, "fresh selected-route proof required")
		return fmt.Errorf("role %q recovery identity changed before admission could reopen", name)
	}
	if err := m.selectedRoutes.verifyOwnedRecoveryProof(ctx, reservation.currentIdentity(), reservation); err != nil {
		m.policyMu.Unlock()
		m.failManagedRecoveryProof(name, reservation, err)
		return err
	}
	if err := m.verifyManagedRecoveryPublication(name, reservation); err != nil {
		m.policyMu.Unlock()
		m.failManagedRecoveryProof(name, reservation, err)
		return err
	}
	if !m.managedRecoveryAttemptCurrent(name, reservation, attempt) || !m.managedRecoveryIdentityCurrent(name, reservation) {
		m.policyMu.Unlock()
		m.releaseManagedRecoveryReservation(name, reservation, "fresh selected-route proof required")
		return fmt.Errorf("role %q recovery identity changed before admission could reopen", name)
	}
	generation, valid := m.selectedRoutes.nextRecoveryGeneration(name, reservation)
	if !valid {
		m.policyMu.Unlock()
		err := fmt.Errorf("selected-route freeze ownership changed before publication generation advanced")
		m.failManagedRecoveryProof(name, reservation, err)
		return fmt.Errorf("role %q %w", name, err)
	}
	identity := reservation.currentIdentity()
	productRole, _ := m.product.Role(name)
	recoveryTrace("managed-recovery-finalize-start role=%q reservation=%p attempt=%d operation=%d toad_generation=%d underlay_epoch=%d identity_route_generation=%d current_route_generation=%d publication_generation=%d requested_publication_generation=%d",
		name, reservation, attempt, identity.Operation, identity.ToadGeneration, identity.UnderlayEpoch,
		identity.SelectedRouteGeneration, m.selectedRoutes.currentGeneration(name), productRole.Publication.Generation, generation)
	if !m.selectedRoutes.finalizeRecovery(name, reservation, generation, func() bool {
		if m.preserveManagedRecoveryForProcessExit(name, reservation, attempt) {
			return false
		}
		if !m.managedRecoveryAttemptCurrent(name, reservation, attempt) || !m.managedRecoveryIdentityCurrent(name, reservation) {
			return false
		}
		if err := m.selectedRoutes.verifyOwnedRecoveryProof(ctx, reservation.currentIdentity(), reservation); err != nil {
			recoveryTrace("managed-recovery-finalize-proof-rejected role=%q reservation=%p attempt=%d error=%q", name, reservation, attempt, err)
			return false
		}
		if err := m.verifyManagedRecoveryPublication(name, reservation); err != nil {
			recoveryTrace("managed-recovery-finalize-publication-rejected role=%q reservation=%p attempt=%d error=%q", name, reservation, attempt, err)
			return false
		}
		return true
	}, func() bool {
		if m.preserveManagedRecoveryForProcessExit(name, reservation, attempt) {
			return false
		}
		return m.commitManagedRecoveryReady(name, reservation, generation)
	}) {
		if m.preserveManagedRecoveryForProcessExit(name, reservation, attempt) {
			m.policyMu.Unlock()
			return errManagedProcessExitObserved
		}
		m.policyMu.Unlock()
		err := fmt.Errorf("selected-route freeze ownership changed before admission reopened")
		m.failManagedRecoveryProof(name, reservation, err)
		return fmt.Errorf("role %q %w", name, err)
	}
	m.mu.Lock()
	if current, exists := m.roles[name]; exists && current.recoveryReservation == reservation {
		current.recoveryReservation = nil
		current.recoveryInFlight = false
		current.validationPendingEpoch = 0
		// The pending material epoch is consumed only after route ownership and
		// publication have both been proved for the exact current recovery
		// identity above.
		current.recoveryPendingEpoch = 0
		m.roles[name] = current
	}
	m.mu.Unlock()
	m.product.SetRetrySchedule(name, time.Time{})
	m.policyMu.Unlock()
	return nil
}

func (m *Manager) verifyManagedRecoveryPublication(name string, reservation *managedRecoveryReservation) error {
	if reservation == nil {
		return fmt.Errorf("selected-route recovery reservation is missing")
	}
	identity := reservation.currentIdentity()
	m.mu.Lock()
	current, exists := m.roles[name]
	product, productOK := m.product.Role(name)
	zone, iface := "", ""
	if exists && current.cfg != nil {
		zone = current.cfg.EffectiveEndpointPolicy().Zone
		iface = current.observed.Interface.Name
	}
	valid := exists && productOK && current.enabled && current.process != nil && current.stateValid &&
		current.recoveryReservation == reservation && current.observed.RouteReady &&
		current.observed.Generation == identity.ToadGeneration &&
		m.managedActivationID == identity.ActivationID && m.modeGeneration == identity.ModeGeneration &&
		m.underlay.Epoch == identity.UnderlayEpoch && product.ToadGeneration == identity.ToadGeneration &&
		product.Operation == identity.Operation && product.ValidatedEpoch == identity.UnderlayEpoch && product.Validation.Healthy &&
		product.Publication.Published && zone != "" && product.Publication.Zone == zone &&
		product.Publication.Interface == iface && product.Publication.Generation == identity.SelectedRouteGeneration
	m.mu.Unlock()
	if !valid {
		return fmt.Errorf("role %q has no current publication and runtime proof for this recovery identity", name)
	}
	return nil
}

func (m *Manager) commitManagedRecoveryReady(name string, reservation *managedRecoveryReservation, generation uint64) bool {
	if reservation == nil {
		return false
	}
	identity := reservation.currentIdentity()
	return m.product.CommitManagedRecoveryReady(
		name,
		identity.Operation,
		identity.ToadGeneration,
		identity.UnderlayEpoch,
		identity.SelectedRouteGeneration,
		generation,
	)
}

func (m *Manager) failManagedRecoveryProof(name string, reservation *managedRecoveryReservation, err error) {
	if reservation == nil {
		return
	}
	identity := reservation.currentIdentity()
	m.mu.Lock()
	current, exists := m.roles[name]
	product, productOK := m.product.Role(name)
	stillCurrent := exists && current.enabled && current.process == reservation.expectedProcess &&
		current.recoveryReservation == reservation && m.managedActivationID == identity.ActivationID &&
		m.modeGeneration == identity.ModeGeneration && m.underlay.Epoch == identity.UnderlayEpoch &&
		productOK && product.Operation == identity.Operation && product.ToadGeneration == identity.ToadGeneration
	m.mu.Unlock()
	if stillCurrent && m.selectedRoutes.ownsRecoveryReservation(name, reservation) {
		_ = m.product.SetRecovery(name, product.Recovery, core.RoleRecovering,
			"fresh selected-route proof required: "+err.Error())
	}
	m.releaseManagedRecoveryReservation(name, reservation, "fresh selected-route proof required: "+err.Error())
}

func (m *Manager) scheduleManagedRecoveryRetry(driver core.RecoveryDriver, name string, reservation *managedRecoveryReservation) {
	if reservation == nil {
		return
	}
	m.mu.Lock()
	current, exists := m.roles[name]
	restartToad := reservation.action == core.ActionRestartToad
	if !exists || current.recoveryReservation != reservation || current.recoveryInFlight || reservation.retryPending ||
		!current.enabled || (current.process == nil && !restartToad) {
		m.mu.Unlock()
		return
	}
	product, productOK := m.product.Role(name)
	identity := reservation.currentIdentity()
	if !productOK || product.State != core.RoleRecovering || product.Operation != identity.Operation {
		m.mu.Unlock()
		m.releaseManagedRecoveryReservation(name, reservation, "fresh selected-route proof required")
		return
	}
	if m.underlay.Epoch != identity.UnderlayEpoch {
		latestEpoch := m.underlay.Epoch
		waitingForNewUnderlay := restartToad && current.process == nil && latestEpoch > identity.UnderlayEpoch
		if waitingForNewUnderlay {
			current.recoveryInFlight = false
			current.recoveryPendingEpoch = max(current.recoveryPendingEpoch, latestEpoch)
			reservation.retryPending = false
			m.roles[name] = current
			m.bumpLocked()
		}
		attempt := reservation.attemptRevision
		m.mu.Unlock()
		if waitingForNewUnderlay {
			m.product.SetRetrySchedule(name, time.Time{})
			m.resumeManagedRecoveryAfterExit(name, reservation, attempt)
			return
		}
		m.releaseManagedRecoveryReservation(name, reservation, "fresh selected-route proof required")
		return
	}
	if m.recoveryBackoffs == nil {
		m.recoveryBackoffs = make(map[string]*supervisor.Backoff)
	}
	backoff := m.recoveryBackoffs[name]
	if backoff == nil {
		backoff = &supervisor.Backoff{}
		m.recoveryBackoffs[name] = backoff
	}
	delay := backoff.Next()
	reservation.retryPending = true
	if !m.product.SetRetrySchedule(name, time.Now().Add(delay)) {
		reservation.retryPending = false
		m.mu.Unlock()
		m.releaseManagedRecoveryReservation(name, reservation, "fresh selected-route proof required")
		return
	}
	m.mu.Unlock()

	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		<-timer.C

		m.mu.Lock()
		current, exists := m.roles[name]
		if !exists || current.recoveryReservation != reservation || !reservation.retryPending {
			m.mu.Unlock()
			return
		}
		reservation.retryPending = false
		canRetry := current.enabled && !current.recoveryInFlight && (current.process != nil || restartToad)
		attempt := uint64(0)
		if canRetry {
			current.recoveryInFlight = true
			reservation.attemptRevision++
			attempt = reservation.attemptRevision
			if restartToad {
				reservation.handoffPending = false
				delete(m.restartHandoffPending, name)
			}
			m.roles[name] = current
		}
		m.mu.Unlock()
		m.product.SetRetrySchedule(name, time.Time{})
		if !canRetry || (restartToad && !m.managedProcessExitRecoveryCurrent(name, reservation, attempt)) ||
			(!restartToad && !m.managedRecoveryIdentityCurrent(name, reservation)) {
			m.releaseManagedRecoveryReservation(name, reservation, "fresh selected-route proof required")
			return
		}
		if restartToad {
			go m.recoverManagedProcessExit(driver, name, reservation, attempt)
		} else {
			go m.recoverManagedSelectedRetry(driver, name, reservation, attempt)
		}
	}()
}

func (m *Manager) recoverRole(driver core.RecoveryDriver, name string, operation, epoch uint64) (retErr error) {
	defer func() {
		m.finishRecoveryAttempt(driver, name, operation, epoch, retErr)
	}()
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
	productRole, productOK := m.product.Role(name)
	m.mu.Lock()
	currentRole, managerRoleOK := m.roles[name]
	reservation := "none"
	reservationAttempt := uint64(0)
	if managerRoleOK && currentRole.recoveryReservation != nil {
		reservation = fmt.Sprintf("%p", currentRole.recoveryReservation)
		reservationAttempt = currentRole.recoveryReservation.attemptRevision
	}
	processPID := 0
	if managerRoleOK {
		processPID = recoveryProcessPID(currentRole.process)
	}
	currentEpoch := m.underlay.Epoch
	pendingEpoch := currentRole.recoveryPendingEpoch
	inFlight := currentRole.recoveryInFlight
	m.mu.Unlock()
	recoveryTrace("attempt-start role=%q operation=%d requested_epoch=%d current_epoch=%d pending_epoch=%d state=%q toad_generation=%d process_pid=%d in_flight=%t reservation=%s reservation_attempt=%d product_role=%t", name, operation, epoch, currentEpoch, pendingEpoch, productRole.State, productRole.ToadGeneration, processPID, inFlight, reservation, reservationAttempt, productOK)
	failureIdentity, failureIdentityCurrent := m.captureRecoveryFailureIdentity(name, operation, epoch)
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
	if failureIdentityCurrent {
		m.trackRecoveryFailure(name, failureIdentity, err)
	}
	if err == nil {
		m.product.SetRetrySchedule(name, time.Time{})
		m.mu.Lock()
		delete(m.recoveryBackoffs, name)
		delete(m.recoveryRetryPending, name)
		delete(m.restartHandoffPending, name)
		if current, ok := m.roles[name]; ok {
			current.validationPendingEpoch = 0
			m.roles[name] = current
		}
		m.mu.Unlock()
		return nil
	}
	if errors.Is(err, parking.ErrRoutesStillParked) {
		// finishRecoveryAttempt either replays a newer underlay immediately or
		// releases the owner and arms the ordinary bounded retry.
		return err
	}
	if errors.Is(err, core.ErrValidationPending) {
		// The stable route target is still authoritative; only protocol health
		// is pending. Release the recovery worker so a later healthy snapshot
		// can re-enter scheduleValidation without replaying RestartTransport.
		m.mu.Lock()
		if current, ok := m.roles[name]; ok {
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
		// finishRecoveryAttempt releases the owner and binds the replacement
		// handoff to the latest material underlay epoch.
		return err
	}
	m.mu.Lock()
	if current, ok := m.roles[name]; ok {
		current.validationPendingEpoch = 0
		m.roles[name] = current
	}
	m.mu.Unlock()
	return err
}

// finishRecoveryAttempt is the single release point for a recovery owner. If
// an underlay epoch arrived while the attempt was running, keep the same role
// reservation and immediately replay the full sequence against the latest
// snapshot. This closes the lost-wakeup window between a worker finishing and
// the underlay observer scheduling its next recovery.
func (m *Manager) finishRecoveryAttempt(driver core.RecoveryDriver, name string, operation, epoch uint64, result error) {
	m.mu.Lock()
	current, exists := m.roles[name]
	if !exists {
		m.mu.Unlock()
		return
	}
	if errors.Is(result, core.ErrRecoveryCancelled) || !current.enabled {
		current.recoveryInFlight = false
		current.recoveryPendingEpoch = 0
		m.roles[name] = current
		m.mu.Unlock()
		return
	}

	latestEpoch := m.underlay.Epoch
	pendingEpoch := current.recoveryPendingEpoch
	if latestEpoch > pendingEpoch {
		pendingEpoch = latestEpoch
	}
	productRole, productExists := m.product.Role(name)
	operationCurrent := productExists && productRole.Operation == operation
	shouldReplay := pendingEpoch > epoch && operationCurrent && current.process != nil &&
		current.recoveryReservation == nil && !m.suspended
	processPID := recoveryProcessPID(current.process)
	reservation := "none"
	reservationAttempt := uint64(0)
	if current.recoveryReservation != nil {
		reservation = fmt.Sprintf("%p", current.recoveryReservation)
		reservationAttempt = current.recoveryReservation.attemptRevision
	}
	recoveryTrace("attempt-finish role=%q operation=%d attempt_epoch=%d latest_epoch=%d pending_epoch=%d result=%v state=%q process_pid=%d operation_current=%t in_flight=%t reservation=%s reservation_attempt=%d replay=%t", name, operation, epoch, latestEpoch, pendingEpoch, result, productRole.State, processPID, operationCurrent, current.recoveryInFlight, reservation, reservationAttempt, shouldReplay)

	if errors.Is(result, core.ErrToadRestartPending) {
		current.recoveryInFlight = false
		current.recoveryPendingEpoch = 0
		current.validationPendingEpoch = 0
		m.restartHandoffPending[name] = true
		m.roles[name] = current
		if latestEpoch == 0 {
			latestEpoch = epoch
		}
		m.mu.Unlock()
		m.watchRestartHandoff(driver, name, operation, latestEpoch, 0)
		return
	}

	if shouldReplay {
		current.recoveryPendingEpoch = 0
		current.recoveryInFlight = true
		m.roles[name] = current
		m.mu.Unlock()
		go m.recoverRole(driver, name, operation, pendingEpoch)
		return
	}

	current.recoveryInFlight = false
	current.recoveryPendingEpoch = 0
	m.roles[name] = current
	m.mu.Unlock()

	if errors.Is(result, parking.ErrRoutesStillParked) {
		m.scheduleRecoveryRetry(driver, name, operation, epoch)
	}
}

// discardRecoveryTransaction drops every piece of bookkeeping a cancelled
// recovery worker left behind. The canceller (explicit disconnect) owns the
// role's terminal state, so nothing here mutates product state.
func (m *Manager) discardRecoveryTransaction(name string) {
	m.mu.Lock()
	if current, ok := m.roles[name]; ok {
		current.recoveryInFlight = false
		current.recoveryPendingEpoch = 0
		current.validationPendingEpoch = 0
		m.roles[name] = current
	}
	delete(m.recoveryBackoffs, name)
	delete(m.failureStreak, name)
	delete(m.failureIdentity, name)
	delete(m.recoveryRetryPending, name)
	m.mu.Unlock()
	m.product.SetRetrySchedule(name, time.Time{})
}

// watchRestartHandoff bounds the wait for a replacement toad generation. The handoff
// leaves process-level progress to the replacement, but a replacement that stays alive
// without publishing never reports a new generation: the role would remain Recovering
// for ever and the aggregate would never return to Ready. After the deadline the handoff
// is dropped and recovery is scheduled again against the live process.
func (m *Manager) watchRestartHandoff(driver core.RecoveryDriver, name string, operation, epoch uint64, attempt uint64) {
	go func() {
		timer := time.NewTimer(time.Duration(restartHandoffDeadline.Load()))
		defer timer.Stop()
		<-timer.C

		m.mu.Lock()
		r, ok := m.roles[name]
		productRole, productOK := m.product.Role(name)
		reservation := (*managedRecoveryReservation)(nil)
		if ok {
			reservation = r.recoveryReservation
		}
		if !ok || !productOK || !m.restartHandoffPending[name] || !r.enabled || r.process == nil ||
			productRole.Operation != operation || m.underlay.Epoch != epoch {
			m.mu.Unlock()
			return
		}
		delete(m.restartHandoffPending, name)
		if reservation != nil && reservation.action == core.ActionRestartToad {
			if !reservation.handoffPending || reservation.expectedProcess != r.process ||
				(attempt != 0 && reservation.attemptRevision != attempt) {
				m.mu.Unlock()
				return
			}
			reservation.handoffPending = false
			reservation.attemptRevision++
			attempt = reservation.attemptRevision
			r.recoveryInFlight = true
			m.roles[name] = r
			m.mu.Unlock()
			go m.recoverManagedProcessExit(driver, name, reservation, attempt)
			return
		}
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

func (m *Manager) captureRecoveryFailureIdentity(name string, operation, epoch uint64) (recoveryFailureIdentity, bool) {
	m.mu.Lock()
	current, exists := m.roles[name]
	productRole, productOK := m.product.Role(name)
	if !exists || !productOK || !current.enabled || !productRole.Desired || m.shuttingDown || m.suspended ||
		productRole.Operation != operation || m.underlay.Epoch != epoch {
		m.mu.Unlock()
		return recoveryFailureIdentity{}, false
	}
	identity := recoveryFailureIdentity{
		operation:      productRole.Operation,
		toadGeneration: productRole.ToadGeneration,
		underlayEpoch:  m.underlay.Epoch,
		activationID:   m.managedActivationID,
		modeGeneration: m.modeGeneration,
		process:        current.process,
		reservation:    current.recoveryReservation,
	}
	if current.recoveryReservation != nil {
		identity.attemptRevision = current.recoveryReservation.attemptRevision
		identity.selectedRouteGeneration = current.recoveryReservation.currentIdentity().SelectedRouteGeneration
	}
	m.mu.Unlock()
	return identity, true
}

func (m *Manager) clearRecoveryFailureStreak(name string, identity recoveryFailureIdentity) {
	m.mu.Lock()
	if recorded, exists := m.failureIdentity[name]; exists && recorded.same(identity) {
		delete(m.failureIdentity, name)
		delete(m.failureStreak, name)
	}
	m.mu.Unlock()
}

func (m *Manager) recoveryFailureThresholdReachedLocked(name string, current *role, productRole core.RoleRuntime) bool {
	if current == nil || m.failureStreak[name] < 3 {
		return false
	}
	recorded, exists := m.failureIdentity[name]
	if !exists {
		return false
	}
	identity, valid := m.captureRecoveryFailureIdentityLocked(name, current, productRole, true)
	return valid && recorded.same(identity)
}

func transientRecoveryFailure(err error) bool {
	return errors.Is(err, core.ErrValidationPending) ||
		errors.Is(err, core.ErrUnderlayChanged) ||
		errors.Is(err, core.ErrUnderlayPathUnavailable) ||
		errors.Is(err, core.ErrEndpointResolutionPending) ||
		errors.Is(err, core.ErrToadRestartPending) ||
		errors.Is(err, core.ErrRecoveryCancelled) ||
		errors.Is(err, parking.ErrRoutesStillParked)
}

// trackRecoveryFailure counts hard failures for one exact recovery identity.
// Three such failures mark runtime execution Failed, but never change the
// operator's durable desired intent. DisconnectRole serializes this commit
// under policyMu, so an explicit disconnect remains the only owner of false.
func (m *Manager) trackRecoveryFailure(name string, identity recoveryFailureIdentity, err error) {
	if err == nil || transientRecoveryFailure(err) {
		m.clearRecoveryFailureStreak(name, identity)
		return
	}

	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	m.mu.Lock()
	current, exists := m.roles[name]
	productRole, productOK := m.product.Role(name)
	currentIdentity, identityCurrent := m.captureRecoveryFailureIdentityLocked(name, current, productRole, exists && productOK)
	if !identityCurrent || !identity.same(currentIdentity) {
		m.mu.Unlock()
		return
	}
	if m.failureStreak == nil {
		m.failureStreak = make(map[string]int)
	}
	if m.failureIdentity == nil {
		m.failureIdentity = make(map[string]recoveryFailureIdentity)
	}
	if recorded, ok := m.failureIdentity[name]; !ok || !recorded.same(identity) {
		m.failureIdentity[name] = identity
		m.failureStreak[name] = 0
	}
	streak := m.failureStreak[name] + 1
	m.failureStreak[name] = streak
	current.lastError = err.Error()
	m.roles[name] = current
	if streak < 3 {
		m.mu.Unlock()
		return
	}
	failedState := productRole.Recovery
	failedState.Step = core.RecoveryStartTransport
	failedState.Operation = identity.operation
	failedState.Epoch = identity.underlayEpoch
	_ = m.product.SetRecovery(name, failedState, core.RoleFailed, err.Error())
	m.bumpLocked()
	m.mu.Unlock()
	Debugf("role=%q failed after %d consecutive errors in operation=%d epoch=%d: %v", name, streak, identity.operation, identity.underlayEpoch, err)
}

// captureRecoveryFailureIdentityLocked builds the recovery identity while
// Manager.mu protects role identity. A selected-route generation is included
// when an existing managed reservation owns that proof.
func (m *Manager) captureRecoveryFailureIdentityLocked(
	name string,
	current *role,
	productRole core.RoleRuntime,
	rolesExist bool,
) (recoveryFailureIdentity, bool) {
	if !rolesExist || current == nil || !current.enabled || !productRole.Desired || m.shuttingDown || m.suspended {
		return recoveryFailureIdentity{}, false
	}
	identity := recoveryFailureIdentity{
		operation:      productRole.Operation,
		toadGeneration: productRole.ToadGeneration,
		underlayEpoch:  m.underlay.Epoch,
		activationID:   m.managedActivationID,
		modeGeneration: m.modeGeneration,
		process:        current.process,
		reservation:    current.recoveryReservation,
	}
	if current.recoveryReservation != nil {
		identity.attemptRevision = current.recoveryReservation.attemptRevision
		identity.selectedRouteGeneration = current.recoveryReservation.currentIdentity().SelectedRouteGeneration
	}
	return identity, true
}

func (m *Manager) scheduleRecoveryRetry(driver core.RecoveryDriver, name string, operation, epoch uint64) {
	m.mu.Lock()
	if m.recoveryRetryPending[name] || m.underlay.Epoch != epoch {
		m.mu.Unlock()
		return
	}
	productRole, ok := m.product.Role(name)
	r, roleOK := m.roles[name]
	if !ok || !roleOK || !r.enabled || r.process == nil || r.recoveryReservation != nil ||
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
		canRetry := roleOK && productOK && r.enabled && r.process != nil && r.recoveryReservation == nil &&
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
		BypassMode:                  m.effectiveBypassModeLocked(),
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
		if err := m.protectStartupBypassDrainCheckpoints(state); err != nil {
			return fmt.Errorf("restore all-off checkpoint receipt guard: %w", err)
		}
		return nil
	}
	m.applyManagedMarker(state.Marker)
	// The receipt's raw checkpoint witnesses become immutable immediately
	// after the committed marker is applied and before any checkpoint restore
	// or later startup path can write a new generation.
	if err := m.protectStartupBypassDrainCheckpoints(state); err != nil {
		return fmt.Errorf("restore all-off checkpoint receipt guard: %w", err)
	}
	return m.restoreManagedCheckpoints(state.Marker)
}

// SetStartupBootstrapReadOnly exposes only bootstrap-safe reads while the
// systemd service must make its control socket available before startup
// recovery has finished.
func (m *Manager) SetStartupBootstrapReadOnly(readOnly bool) {
	m.mu.Lock()
	m.bootstrapReadOnly = readOnly
	m.mu.Unlock()
}

// SetStartupLeshyObserver injects observed systemd/process facts for a
// deterministic startup test. Packaged startup leaves it nil and uses the
// platform systemd and /proc readers.
func (m *Manager) SetStartupLeshyObserver(observer StartupLeshyObserver) {
	m.leshyStartupMu.Lock()
	m.leshyStartupObserver = observer
	m.leshyStartupMu.Unlock()
}

// SetManagedInterfaceVerifier replaces the platform ownership check. Packaged
// startup leaves it untouched; deterministic startup tests use this to avoid
// depending on a real VPN interface or NetworkManager service.
func (m *Manager) SetManagedInterfaceVerifier(verifier platform.ManagedInterfaceVerifier) {
	if verifier == nil {
		return
	}
	m.mu.Lock()
	m.interfaceOwnership = verifier
	m.mu.Unlock()
}

// MarkStartupReady flips the application-readiness flag exactly once, after
// startup recovery and route-authority proof have completed. It also opens the
// normal control API mutation surface.
func (m *Manager) MarkStartupReady() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.startupReady = true
	m.bootstrapReadOnly = false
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

// effectiveBypassModeLocked returns the committed effective default owner,
// normalized to "direct" when nothing owns the catch-all. Callers hold m.mu.
func (m *Manager) effectiveBypassModeLocked() string {
	mode := m.bypassModeLocked()
	if mode == "" {
		return config.BypassDirect
	}
	return mode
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
	if m.profileCompositionNeedsRestart {
		return fmt.Errorf("%s is unavailable until kikimora-core restarts to recover profile composition", action)
	}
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
		done := m.bypassRecoveryDone
		m.mu.Unlock()
		if done != nil {
			<-done
		}
		return nil
	}
	m.shuttingDown = true
	if m.monitorCancel != nil {
		m.monitorCancel()
	}
	recoveryCancel := m.bypassRecoveryCancel
	recoveryDone := m.bypassRecoveryDone
	names := m.namesLocked()
	driver := m.recoveryDriver
	m.mu.Unlock()
	if recoveryCancel != nil {
		recoveryCancel()
	}
	if recoveryDone != nil {
		<-recoveryDone
	}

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
	if releaseErr := errors.Join(errs...); releaseErr != nil {
		return releaseErr
	}
	return m.regenerateLeshyConfigForGracefulStop()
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
