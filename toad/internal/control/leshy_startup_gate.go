package control

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
)

const DefaultLeshyStartupGateAddress = "/run/kikimora/leshy-startup.sock"

const coreStartupBarrierPurpose = "core-startup-barrier"

const leshyReloadPermitLifetime = 60 * time.Second

type leshyReloadPermitKind uint8

const (
	leshyReloadPermitBypassHandover leshyReloadPermitKind = iota + 1
	leshyReloadPermitStartupAllOff
	leshyReloadPermitAllOffDrainReceipt
	leshyReloadPermitDirectOwnerConnectRole
	leshyReloadPermitDirectOwnerConnectAllPromotion
	leshyReloadPermitProfileDefaultForward
	leshyReloadPermitProfileDefaultRollback
	leshyReloadPermitManagedRoleRetirement
	leshyReloadPermitBypassOwnerWithoutRecords
)

type leshyReloadPermit struct {
	kind                        leshyReloadPermitKind
	attemptID                   string
	stateDir                    string
	journalID                   string
	journalPhase                ProfileSwitchPhase
	journalPermitRevision       uint64
	stopRequestID               string
	drainReceipt                *BypassDrainReceipt
	retirementRecords           []managedRoleRetirement
	compositionTransitionActive bool
	compositionTransitionID     string
	compositionIdentity         leshyCompositionPermitIdentity
	bypassTransitionOperationID string
	bypassTransitionEpoch       uint64
	sourceRole                  string
	targetMode                  string
	publicationRole             string
	publicationZone             string
	publicationInterface        string
	publicationGeneration       uint64
	publicationToadGeneration   uint64
	configuredOwner             string
	desired                     PersistedDesiredState
	marker                      managedModeMarker
	markerSHA256                [sha256.Size]byte
	managedRoles                []string
	activationID                string
	modeGeneration              uint64
	configPath                  string
	configSHA256                [sha256.Size]byte
	policyFingerprint           [sha256.Size]byte
	configFileIdentity          startupFileIdentity
	binaryPath                  string
	binarySHA256                [sha256.Size]byte
	binaryFileIdentity          startupFileIdentity
	execStartArgs               []string
	oldInvocationID             string
	claimedInvocation           string
	startupRecovery             bool
	bindInvocationOnPeer        bool
	expectedInvocationID        string
	expectedJobID               string
	expiresAt                   time.Time
}

func leshyReloadPermitKindName(kind leshyReloadPermitKind) string {
	switch kind {
	case leshyReloadPermitBypassHandover:
		return "bypass-handover"
	case leshyReloadPermitStartupAllOff:
		return "startup-all-off"
	case leshyReloadPermitAllOffDrainReceipt:
		return "all-off-drain-receipt"
	case leshyReloadPermitDirectOwnerConnectRole:
		return "direct-owner-connect-role"
	case leshyReloadPermitDirectOwnerConnectAllPromotion:
		return "direct-owner-connect-all-promotion"
	case leshyReloadPermitProfileDefaultForward:
		return "profile-default-forward"
	case leshyReloadPermitProfileDefaultRollback:
		return "profile-default-rollback"
	case leshyReloadPermitManagedRoleRetirement:
		return "managed-role-retirement"
	case leshyReloadPermitBypassOwnerWithoutRecords:
		return "bypass-owner-without-records"
	default:
		return "none"
	}
}

// traceLeshyStartupGate records only state transitions in the opt-in core
// debug log. attemptKey is used only for in-memory de-duplication and is never
// written, so invocation, job and permit identifiers stay out of diagnostics.
func (m *Manager) traceLeshyStartupGate(attemptKey, event string) {
	if !debugEnabled() {
		return
	}
	key := attemptKey + "\x00" + event
	m.leshyStartupTraceMu.Lock()
	if m.lastLeshyStartupTrace == key {
		m.leshyStartupTraceMu.Unlock()
		return
	}
	m.lastLeshyStartupTrace = key
	m.leshyStartupTraceMu.Unlock()
	Debugf("leshy-startup-gate %s", event)
}

// StartupLeshyServiceIdentity is the systemd identity used by the startup
// recovery proof.
type StartupLeshyServiceIdentity struct {
	InvocationID     string
	ActiveState      string
	Type             string
	MainPID          int
	ControlPID       int
	Job              string
	ControlGroup     string
	BinaryPath       string
	ConfigPath       string
	ExecStartArgs    []string
	ExecStartPreArgs []string
}

type leshyServiceIdentity = StartupLeshyServiceIdentity

func startupRecoveryOldInvocation(service leshyServiceIdentity, jobType string, jobActive bool) (string, error) {
	if jobActive && jobType == "start" {
		if service.InvocationID == "" && (service.ActiveState == "inactive" || service.ActiveState == "failed") {
			return "", nil
		}
		if service.InvocationID != "" && (service.ActiveState == "activating" || service.ActiveState == "active") {
			return service.InvocationID, nil
		}
		return "", fmt.Errorf("the Leshy start job has an inconsistent service identity")
	}
	switch service.ActiveState {
	case "inactive", "failed":
		if service.MainPID != 0 || service.ControlPID != 0 {
			return "", fmt.Errorf("Leshy is %s but still has a process", service.ActiveState)
		}
		return "", nil
	case "active":
		if service.InvocationID == "" || service.MainPID <= 0 {
			return "", fmt.Errorf("active Leshy has no complete invocation identity")
		}
		return service.InvocationID, nil
	case "activating":
		if service.InvocationID == "" {
			return "", fmt.Errorf("activating Leshy has no invocation identity")
		}
		return service.InvocationID, nil
	default:
		return "", fmt.Errorf("Leshy is in unsupported systemd state %q", service.ActiveState)
	}
}

// startupRecoveryPermitIdentity distinguishes an old Leshy process from the
// first normal systemd start job already ordered behind core startup. A
// waiting job is captured now but cannot consume its permit until its
// authenticated ExecStartPre peer appears. An invocation created for that
// same job is not stale merely because it predates permit publication.
func startupRecoveryPermitIdentity(
	service leshyServiceIdentity,
	jobID, jobType string,
	jobActive bool,
) (oldInvocationID, expectedJobID string, bindInvocationOnPeer bool, err error) {
	if jobType == "start" && jobID != "" {
		switch service.ActiveState {
		case "inactive", "failed":
			if service.MainPID != 0 || service.ControlPID != 0 {
				return "", "", false, fmt.Errorf("Leshy is %s but still has a process", service.ActiveState)
			}
			return "", jobID, true, nil
		case "activating":
			if service.MainPID == 0 {
				return "", jobID, true, nil
			}
		}
	}
	oldInvocationID, err = startupRecoveryOldInvocation(service, jobType, jobActive)
	return oldInvocationID, "", false, err
}

// StartupLeshyProcessIdentity contains the process facts that must match the
// authorized Leshy unit before startup readiness can open.
type StartupLeshyProcessIdentity struct {
	PID            int
	StartTimeTicks uint64
	Cgroup         string
}

type startupFileIdentity struct {
	SHA256  [sha256.Size]byte
	Device  uint64
	Inode   uint64
	Size    int64
	Mode    os.FileMode
	ModTime time.Time
	Owner   uint32
}

// StartupLeshyPeerIdentity contains the peer facts checked by the private
// ExecStartPre gate before it consumes a startup permit.
type StartupLeshyPeerIdentity struct {
	PID            int
	UID            uint32
	StartTimeTicks uint64
	Cgroup         string
	Command        []string
	InvocationID   string
	JobID          string
}

// StartupLeshyObserver is a narrow test seam for systemd and process
// observations. A nil observer always uses the real platform readers.
type StartupLeshyObserver interface {
	ReadServiceIdentity() (StartupLeshyServiceIdentity, error)
	ReadUnitJob() (id, jobType string, active bool, err error)
	ReadProcessIdentity(pid int) (StartupLeshyProcessIdentity, error)
}

type startupLeshyPeerConsumer interface {
	ConsumeStartupPermit(peer StartupLeshyPeerIdentity, authorize func(invocationID, jobID string) (bool, error)) error
}

// StartupLeshyRecoveryDriver is an optional test seam for the systemd actions
// used when replacing a stale Leshy invocation during startup recovery. An
// injected observer without this driver always fails closed instead of
// mutating the host service.
type StartupLeshyRecoveryDriver interface {
	StopLeshyForStartupRecovery(context.Context) error
	WaitCoreStartForStartupRecovery(context.Context) error
	StartLeshyForStartupRecovery(context.Context) error
}

type startupLeshyMutationGuard interface {
	RejectServiceMutation(action string) error
}

// ValidateStartupLeshyPeerIdentity applies the peer checks shared by the real
// private gate and the injected startup test observer.
func ValidateStartupLeshyPeerIdentity(peer StartupLeshyPeerIdentity) error {
	if peer.PID <= 0 || peer.UID != 0 {
		return fmt.Errorf("Leshy startup gate requires a root-owned service peer")
	}
	if peer.StartTimeTicks == 0 {
		return fmt.Errorf("Leshy startup gate peer lifetime is unavailable")
	}
	if !leshyProcessBelongsToUnit(peer.Cgroup) {
		return fmt.Errorf("Leshy startup gate peer is not in leshy.service")
	}
	prestart := false
	for _, arg := range peer.Command {
		if arg == "wait-leshy-startup" {
			prestart = true
			break
		}
	}
	if !prestart {
		return fmt.Errorf("Leshy startup gate peer is not the packaged prestart command")
	}
	if peer.InvocationID == "" {
		return fmt.Errorf("Leshy startup peer has no systemd invocation identity")
	}
	if peer.JobID == "" {
		return fmt.Errorf("Leshy startup peer has no systemd job identity")
	}
	return nil
}

type leshyStartupGateResponse struct {
	Ready bool   `json:"ready"`
	Error string `json:"error,omitempty"`
}

func (m *Manager) StartLeshyStartupGate(ctx context.Context, socket string) (<-chan error, error) {
	return startLeshyStartupGate(ctx, socket, m)
}

func (m *Manager) startupLeshyObserver() StartupLeshyObserver {
	m.leshyStartupMu.Lock()
	defer m.leshyStartupMu.Unlock()
	return m.leshyStartupObserver
}

func (m *Manager) readStartupLeshyServiceIdentity() (leshyServiceIdentity, error) {
	if observer := m.startupLeshyObserver(); observer != nil {
		return observer.ReadServiceIdentity()
	}
	return readLeshyServiceIdentity()
}

func (m *Manager) readStartupLeshyUnitJob() (id, jobType string, active bool, err error) {
	if observer := m.startupLeshyObserver(); observer != nil {
		return observer.ReadUnitJob()
	}
	return leshyUnitJob()
}

func (m *Manager) readStartupLeshyProcessIdentity(pid int) (StartupLeshyProcessIdentity, error) {
	if observer := m.startupLeshyObserver(); observer != nil {
		return observer.ReadProcessIdentity(pid)
	}
	return platformReadLeshyProcessIdentity(pid)
}

func leshyProcessBelongsToUnit(cgroup string) bool {
	for _, line := range strings.Split(cgroup, "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) == 3 && (parts[2] == "/system.slice/leshy.service" || strings.HasSuffix(parts[2], "/leshy.service")) {
			return true
		}
	}
	return false
}

func validateStartupLeshyProcessIdentity(process StartupLeshyProcessIdentity, service leshyServiceIdentity) error {
	if service.ActiveState != "active" || service.Type != "exec" || service.InvocationID == "" ||
		service.MainPID <= 0 || process.PID != service.MainPID {
		return fmt.Errorf("Leshy has no matching running MainPID")
	}
	if process.StartTimeTicks == 0 {
		return fmt.Errorf("the running Leshy process has no stable lifetime identity")
	}
	if service.ControlGroup == "" || !processBelongsToCgroup(process.Cgroup, service.ControlGroup) {
		return fmt.Errorf("the running Leshy process does not belong to the authorized unit")
	}
	if err := validateStartupLeshyExecStart(service, nil); err != nil {
		return err
	}
	return nil
}

func validateStartupLeshyExecStart(service leshyServiceIdentity, expected []string) error {
	if service.Type != "exec" {
		return fmt.Errorf("the Leshy unit must use Type=exec")
	}
	if len(service.ExecStartArgs) != 2 || !filepath.IsAbs(service.ExecStartArgs[0]) || !filepath.IsAbs(service.ExecStartArgs[1]) ||
		service.BinaryPath != service.ExecStartArgs[0] || service.ConfigPath != service.ExecStartArgs[1] {
		return fmt.Errorf("the Leshy unit must use a direct absolute ExecStart binary and config")
	}
	if expected != nil && !sameStartupCommand(service.ExecStartArgs, expected) {
		return fmt.Errorf("the loaded Leshy ExecStart changed during startup")
	}
	return nil
}

func sameStartupCommand(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func sameStartupLeshyServiceIdentity(left, right leshyServiceIdentity) bool {
	return left.InvocationID == right.InvocationID &&
		left.ActiveState == right.ActiveState &&
		left.Type == right.Type &&
		left.MainPID == right.MainPID &&
		left.ControlPID == right.ControlPID &&
		left.Job == right.Job &&
		left.ControlGroup == right.ControlGroup &&
		left.BinaryPath == right.BinaryPath &&
		left.ConfigPath == right.ConfigPath &&
		sameStartupCommand(left.ExecStartArgs, right.ExecStartArgs) &&
		sameStartupCommand(left.ExecStartPreArgs, right.ExecStartPreArgs)
}

func sameStartupProcessIdentity(left, right StartupLeshyProcessIdentity) bool {
	return left.PID == right.PID && left.StartTimeTicks == right.StartTimeTicks && left.Cgroup == right.Cgroup
}

func processBelongsToCgroup(cgroup, expected string) bool {
	if expected == "" {
		return false
	}
	for _, line := range strings.Split(cgroup, "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) == 3 && parts[2] == expected {
			return true
		}
	}
	return false
}

func (m *Manager) readStartupFileIdentity(path string) (startupFileIdentity, error) {
	return platformReadStartupFileIdentity(path, m.startupLeshyObserver() == nil)
}

func (m *Manager) validateStartupLeshyExecutionAndFiles(permit *leshyReloadPermit) error {
	service, err := m.readStartupLeshyServiceIdentity()
	if err != nil {
		return fmt.Errorf("read the loaded Leshy service identity: %w", err)
	}
	if err := validateStartupLeshyExecStart(service, permit.execStartArgs); err != nil {
		return err
	}
	if service.BinaryPath != permit.binaryPath || service.ConfigPath != permit.configPath {
		return fmt.Errorf("the loaded Leshy ExecStart paths changed during startup")
	}
	binaryIdentity, err := m.readStartupFileIdentity(permit.binaryPath)
	if err != nil || binaryIdentity != permit.binaryFileIdentity {
		return fmt.Errorf("the root-controlled Leshy executable identity changed during startup")
	}
	configIdentity, err := m.readStartupFileIdentity(permit.configPath)
	if err != nil || configIdentity != permit.configFileIdentity {
		return fmt.Errorf("the root-controlled Leshy configuration identity changed during startup")
	}
	return nil
}

func WaitForLeshyStartup(socket string, timeout time.Duration) error {
	return waitForLeshyStartup(socket, timeout)
}

// WaitForCoreStartupBarrier waits for the private Core ExecStartPost query to
// prove either ordinary startup readiness or an already-prepared scoped
// startup-recovery permit. The barrier never consumes that permit.
func WaitForCoreStartupBarrier(socket string, timeout time.Duration) error {
	return waitForCoreStartupBarrier(socket, timeout)
}

func coreStartupBarrierSnapshotReady(snapshot Snapshot) bool {
	return snapshot.StartupReady && snapshot.ModeTransition == "none" &&
		(!snapshot.ManagedMode || snapshot.RouteAuthorityReady)
}

func evaluateCoreStartupBarrier(
	snapshot Snapshot,
	permit *leshyReloadPermit,
	now time.Time,
	jobID, jobType string,
	validate func(*leshyReloadPermit) error,
) (bool, error) {
	if coreStartupBarrierSnapshotReady(snapshot) {
		return true, nil
	}
	if permit == nil || !permit.startupRecovery || permit.attemptID == "" ||
		permit.expectedJobID == "" ||
		permit.expectedJobID != jobID || jobType != "start" ||
		(permit.expectedInvocationID == "" && !permit.bindInvocationOnPeer) ||
		permit.claimedInvocation != "" || !now.Before(permit.expiresAt) {
		return false, nil
	}
	if validate == nil {
		return false, fmt.Errorf("the scoped Leshy startup recovery permit cannot be validated")
	}
	// Validate a private copy. This query must not claim/bind or otherwise
	// consume the one-shot permit; the authenticated Leshy ExecStartPre peer
	// owns that transition.
	candidate := *permit
	if err := validate(&candidate); err != nil {
		return false, fmt.Errorf("the scoped Leshy startup recovery permit no longer validates: %w", err)
	}
	return true, nil
}

func sameCoreStartupBarrierJob(
	expectedJobID, beforeID, beforeType string,
	_ bool,
	afterID, afterType string,
	_ bool,
) bool {
	// Waiting -> running is the normal systemd progression of one queued job.
	// The ID and type, not the state label, establish that it is still the same
	// start attempt.
	return expectedJobID != "" && beforeID == expectedJobID && beforeType == "start" &&
		afterID == expectedJobID && afterType == "start"
}

func coreStartupBarrierPermitStillCurrent(current, approved *leshyReloadPermit, now time.Time) bool {
	return current != nil && approved != nil && current.startupRecovery &&
		current.claimedInvocation == "" && now.Before(current.expiresAt) &&
		reflect.DeepEqual(current, approved)
}

func traceCoreStartupBarrier(
	reason string,
	snapshot Snapshot,
	permit *leshyReloadPermit,
	jobIDBefore, jobTypeBefore string,
	jobActiveBefore bool,
	jobIDAfter, jobTypeAfter string,
	jobActiveAfter bool,
	err error,
) {
	permitState := "absent"
	if permit != nil {
		permitState = fmt.Sprintf("kind=%d startup=%t attempt_set=%t expected_job=%q invocation_set=%t bind_on_peer=%t claimed=%t expired=%t",
			permit.kind,
			permit.startupRecovery,
			permit.attemptID != "",
			permit.expectedJobID,
			permit.expectedInvocationID != "",
			permit.bindInvocationOnPeer,
			permit.claimedInvocation != "",
			!time.Now().Before(permit.expiresAt))
	}
	roles := make([]string, 0, len(snapshot.Roles))
	for _, role := range snapshot.Roles {
		handshakeAge := "unknown"
		if role.Session.LastHandshakeAgeMS != nil {
			handshakeAge = fmt.Sprint(*role.Session.LastHandshakeAgeMS)
		}
		selected := "none"
		if stats := role.SelectedRoutes; stats != nil {
			selected = fmt.Sprintf("registered=%d active=%d parked=%d retiring=%d park_active=%d park_pending=%d",
				stats.Registered, stats.Active, stats.Parked, stats.Retiring, stats.ParkActive, stats.ParkPending)
		}
		roles = append(roles, fmt.Sprintf("%s{state=%q reason=%q route_ready=%t interface=%s/%d generation=%d session_connected=%t handshake_age_ms=%s rx=%d tx=%d validation=%s/%t:%q publication=%t/%s/%d selected={%s} recovery=%v/%d}",
			role.ID,
			role.State,
			role.Reason,
			role.RouteReady,
			role.Interface.Name,
			role.Interface.IfIndex,
			role.Generation,
			role.Session.Connected,
			handshakeAge,
			role.Session.RXBytes,
			role.Session.TXBytes,
			role.Validation.State,
			role.Validation.Healthy,
			role.Validation.Reason,
			role.Publication.Published,
			role.Publication.Interface,
			role.Publication.Generation,
			selected,
			role.Recovery.Step,
			role.Recovery.Attempt))
	}
	errorText := ""
	if err != nil {
		errorText = err.Error()
	}
	Debugf("core-startup-barrier reason=%q startup_ready=%t route_authority_ready=%t managed=%t transition=%q core=%q aggregate=%q active_profile=%q bypass=%q permit={%s} leshy_job_before=%q/%q/%t leshy_job_after=%q/%q/%t roles=[%s] error=%q",
		reason,
		snapshot.StartupReady,
		snapshot.RouteAuthorityReady,
		snapshot.ManagedMode,
		snapshot.ModeTransition,
		snapshot.CoreState,
		snapshot.AggregateState,
		snapshot.ActiveProfile,
		snapshot.BypassMode,
		permitState,
		jobIDBefore,
		jobTypeBefore,
		jobActiveBefore,
		jobIDAfter,
		jobTypeAfter,
		jobActiveAfter,
		strings.Join(roles, ";"),
		errorText)
}

func (m *Manager) coreStartupBarrierReady() (bool, error) {
	snapshot := m.Snapshot()
	if coreStartupBarrierSnapshotReady(snapshot) {
		traceCoreStartupBarrier("strict-route-proof", snapshot, nil, "", "", false, "", "", false, nil)
		return true, nil
	}
	m.leshyStartupMu.Lock()
	var permit *leshyReloadPermit
	if current := m.leshyReloadPermit; current != nil {
		copy := *current
		permit = &copy
	}
	m.leshyStartupMu.Unlock()
	if permit == nil {
		traceCoreStartupBarrier("strict-proof-pending-permit-absent", snapshot, nil, "", "", false, "", "", false, nil)
		return false, nil
	}
	if !permit.startupRecovery || permit.expectedJobID == "" ||
		(permit.expectedInvocationID == "" && !permit.bindInvocationOnPeer) ||
		permit.claimedInvocation != "" || !time.Now().Before(permit.expiresAt) {
		traceCoreStartupBarrier("scoped-permit-ineligible", snapshot, permit, "", "", false, "", "", false, nil)
		return false, nil
	}
	jobIDBefore, jobTypeBefore, jobActiveBefore, err := m.readStartupLeshyUnitJob()
	if err != nil {
		traceCoreStartupBarrier("leshy-job-read-error", snapshot, permit, "", "", false, "", "", false, err)
		return false, err
	}
	ready, err := evaluateCoreStartupBarrier(snapshot, permit, time.Now(), jobIDBefore, jobTypeBefore, m.validateLeshyReloadPermit)
	if err != nil {
		traceCoreStartupBarrier("scoped-permit-validation-error", snapshot, permit, jobIDBefore, jobTypeBefore, jobActiveBefore, "", "", false, err)
		return false, err
	}
	if !ready {
		reason := "scoped-permit-not-ready"
		if jobIDBefore != permit.expectedJobID {
			reason = "scoped-job-id-mismatch"
		} else if jobTypeBefore != "start" {
			reason = "scoped-job-type-mismatch"
		}
		traceCoreStartupBarrier(reason, snapshot, permit, jobIDBefore, jobTypeBefore, jobActiveBefore, "", "", false, nil)
		return false, err
	}
	jobIDAfter, jobTypeAfter, jobActiveAfter, err := m.readStartupLeshyUnitJob()
	if err != nil {
		traceCoreStartupBarrier("leshy-job-recheck-error", snapshot, permit, jobIDBefore, jobTypeBefore, jobActiveBefore, "", "", false, err)
		return false, err
	}
	if !sameCoreStartupBarrierJob(permit.expectedJobID, jobIDBefore, jobTypeBefore, jobActiveBefore,
		jobIDAfter, jobTypeAfter, jobActiveAfter) {
		traceCoreStartupBarrier("scoped-job-changed-during-check", snapshot, permit, jobIDBefore, jobTypeBefore, jobActiveBefore, jobIDAfter, jobTypeAfter, jobActiveAfter, nil)
		return false, nil
	}
	m.leshyStartupMu.Lock()
	current := m.leshyReloadPermit
	stillCurrent := coreStartupBarrierPermitStillCurrent(current, permit, time.Now())
	m.leshyStartupMu.Unlock()
	if !stillCurrent {
		traceCoreStartupBarrier("scoped-permit-changed-during-check", snapshot, permit, jobIDBefore, jobTypeBefore, jobActiveBefore, jobIDAfter, jobTypeAfter, jobActiveAfter, nil)
		return false, nil
	}
	traceCoreStartupBarrier("scoped-permit-ready", snapshot, permit, jobIDBefore, jobTypeBefore, jobActiveBefore, jobIDAfter, jobTypeAfter, jobActiveAfter, nil)
	return true, nil
}

// authorizeLeshyStartup is called only after the Linux listener has verified
// SO_PEERCRED, the leshy.service cgroup and the matching systemd control process.
func (m *Manager) authorizeLeshyStartup(invocationID, jobID string) (bool, error) {
	snapshot := m.Snapshot()
	if snapshot.StartupReady && snapshot.ModeTransition == "none" &&
		(!snapshot.ManagedMode || snapshot.RouteAuthorityReady) {
		m.traceLeshyStartupGate("route-authority", fmt.Sprintf(
			"ready=true reason=route-authority startup_ready=%t route_authority_ready=%t managed_mode=%t mode_transition=%q",
			snapshot.StartupReady, snapshot.RouteAuthorityReady, snapshot.ManagedMode, snapshot.ModeTransition,
		))
		return true, nil
	}

	m.leshyStartupMu.Lock()
	current := m.leshyReloadPermit
	if current == nil {
		m.leshyStartupMu.Unlock()
		m.traceLeshyStartupGate("no-permit/"+invocationID+"/"+jobID, fmt.Sprintf(
			"ready=false reason=permit-absent startup_ready=%t route_authority_ready=%t managed_mode=%t mode_transition=%q permit=none",
			snapshot.StartupReady, snapshot.RouteAuthorityReady, snapshot.ManagedMode, snapshot.ModeTransition,
		))
		return false, nil
	}
	permitSnapshot := *current
	m.leshyStartupMu.Unlock()
	permit := &permitSnapshot
	permitKind := leshyReloadPermitKindName(permit.kind)
	if time.Now().After(permit.expiresAt) {
		m.revokeLeshyReloadPermit(permit.attemptID)
		m.traceLeshyStartupGate(permit.attemptID, fmt.Sprintf(
			"ready=false reason=terminal-permit-expired startup_ready=%t route_authority_ready=%t managed_mode=%t mode_transition=%q permit=%s",
			snapshot.StartupReady, snapshot.RouteAuthorityReady, snapshot.ManagedMode, snapshot.ModeTransition, permitKind,
		))
		return false, fmt.Errorf("the Leshy handover startup permit expired")
	}
	if invocationID == "" || invocationID == permit.oldInvocationID {
		m.traceLeshyStartupGate(permit.attemptID, fmt.Sprintf(
			"ready=false reason=invocation-missing-or-stale startup_ready=%t route_authority_ready=%t managed_mode=%t mode_transition=%q permit=%s invocation_present=%t old_invocation_match=%t",
			snapshot.StartupReady, snapshot.RouteAuthorityReady, snapshot.ManagedMode, snapshot.ModeTransition,
			permitKind, invocationID != "", invocationID != "" && invocationID == permit.oldInvocationID,
		))
		return false, nil
	}
	if permit.startupRecovery {
		if permit.expectedJobID == "" || jobID != permit.expectedJobID {
			m.traceLeshyStartupGate(permit.attemptID, fmt.Sprintf(
				"ready=false reason=recovery-job-mismatch startup_ready=%t route_authority_ready=%t managed_mode=%t mode_transition=%q permit=%s expected_job_present=%t job_match=false invocation_match=%t bind_on_peer=%t",
				snapshot.StartupReady, snapshot.RouteAuthorityReady, snapshot.ManagedMode, snapshot.ModeTransition,
				permitKind, permit.expectedJobID != "", permit.expectedInvocationID == "" || invocationID == permit.expectedInvocationID,
				permit.bindInvocationOnPeer,
			))
			return false, nil
		}
		if permit.expectedInvocationID != "" && invocationID != permit.expectedInvocationID {
			m.traceLeshyStartupGate(permit.attemptID, fmt.Sprintf(
				"ready=false reason=recovery-invocation-mismatch startup_ready=%t route_authority_ready=%t managed_mode=%t mode_transition=%q permit=%s job_match=true invocation_match=false bind_on_peer=%t",
				snapshot.StartupReady, snapshot.RouteAuthorityReady, snapshot.ManagedMode, snapshot.ModeTransition,
				permitKind, permit.bindInvocationOnPeer,
			))
			return false, nil
		}
		if permit.expectedInvocationID == "" && !permit.bindInvocationOnPeer {
			m.traceLeshyStartupGate(permit.attemptID, fmt.Sprintf(
				"ready=false reason=recovery-binding-unavailable startup_ready=%t route_authority_ready=%t managed_mode=%t mode_transition=%q permit=%s job_match=true invocation_match=unbound bind_on_peer=false",
				snapshot.StartupReady, snapshot.RouteAuthorityReady, snapshot.ManagedMode, snapshot.ModeTransition, permitKind,
			))
			return false, nil
		}
	}
	if err := m.validateLeshyReloadPermit(permit); err != nil {
		m.revokeLeshyReloadPermit(permit.attemptID)
		m.traceLeshyStartupGate(permit.attemptID, fmt.Sprintf(
			"ready=false reason=terminal-permit-validation startup_ready=%t route_authority_ready=%t managed_mode=%t mode_transition=%q permit=%s error_type=%T",
			snapshot.StartupReady, snapshot.RouteAuthorityReady, snapshot.ManagedMode, snapshot.ModeTransition, permitKind, err,
		))
		return false, err
	}

	m.leshyStartupMu.Lock()
	current = m.leshyReloadPermit
	if current == nil || current.attemptID != permit.attemptID {
		m.leshyStartupMu.Unlock()
		m.traceLeshyStartupGate(permit.attemptID, fmt.Sprintf(
			"ready=false reason=permit-changed-before-claim startup_ready=%t route_authority_ready=%t managed_mode=%t mode_transition=%q permit=%s",
			snapshot.StartupReady, snapshot.RouteAuthorityReady, snapshot.ManagedMode, snapshot.ModeTransition, permitKind,
		))
		return false, nil
	}
	if time.Now().After(current.expiresAt) {
		m.leshyReloadPermit = nil
		m.leshyStartupMu.Unlock()
		m.traceLeshyStartupGate(permit.attemptID, fmt.Sprintf(
			"ready=false reason=terminal-permit-expired-before-claim startup_ready=%t route_authority_ready=%t managed_mode=%t mode_transition=%q permit=%s",
			snapshot.StartupReady, snapshot.RouteAuthorityReady, snapshot.ManagedMode, snapshot.ModeTransition, permitKind,
		))
		return false, fmt.Errorf("the Leshy handover startup permit expired")
	}
	if current.startupRecovery {
		ready, err := claimStartupLeshyPeer(current, invocationID, jobID)
		jobMatches := jobID != "" && jobID == current.expectedJobID
		invocationMatches := invocationID != "" && current.expectedInvocationID != "" && invocationID == current.expectedInvocationID
		bindOnPeer := current.bindInvocationOnPeer
		m.leshyStartupMu.Unlock()
		if err != nil {
			m.traceLeshyStartupGate(permit.attemptID, fmt.Sprintf(
				"ready=false reason=terminal-startup-permit-claim startup_ready=%t route_authority_ready=%t managed_mode=%t mode_transition=%q permit=%s error_type=%T",
				snapshot.StartupReady, snapshot.RouteAuthorityReady, snapshot.ManagedMode, snapshot.ModeTransition, permitKind, err,
			))
			return false, err
		}
		if !ready {
			m.traceLeshyStartupGate(permit.attemptID, fmt.Sprintf(
				"ready=false reason=%s startup_ready=%t route_authority_ready=%t managed_mode=%t mode_transition=%q permit=%s job_match=%t invocation_match=%t bind_on_peer=%t",
				startupLeshyPeerDenialReason(current, invocationID, jobID), snapshot.StartupReady, snapshot.RouteAuthorityReady, snapshot.ManagedMode, snapshot.ModeTransition,
				permitKind, jobMatches, invocationMatches, bindOnPeer,
			))
			return false, nil
		}
		m.traceLeshyStartupGate(permit.attemptID, fmt.Sprintf(
			"ready=true reason=startup-permit-consumed startup_ready=%t route_authority_ready=%t managed_mode=%t mode_transition=%q permit=%s job_match=true invocation_match=true bind_on_peer=%t",
			snapshot.StartupReady, snapshot.RouteAuthorityReady, snapshot.ManagedMode, snapshot.ModeTransition,
			permitKind, bindOnPeer,
		))
		return true, nil
	}
	if invocationID == "" || invocationID == current.oldInvocationID {
		m.leshyStartupMu.Unlock()
		m.traceLeshyStartupGate(permit.attemptID, fmt.Sprintf(
			"ready=false reason=invocation-missing-or-stale-before-claim startup_ready=%t route_authority_ready=%t managed_mode=%t mode_transition=%q permit=%s invocation_present=%t old_invocation_match=%t",
			snapshot.StartupReady, snapshot.RouteAuthorityReady, snapshot.ManagedMode, snapshot.ModeTransition,
			permitKind, invocationID != "", invocationID != "" && invocationID == current.oldInvocationID,
		))
		return false, nil
	}
	if current.claimedInvocation != "" && current.claimedInvocation != invocationID {
		m.leshyStartupMu.Unlock()
		m.traceLeshyStartupGate(permit.attemptID, fmt.Sprintf(
			"ready=false reason=terminal-permit-claimed-by-other-invocation startup_ready=%t route_authority_ready=%t managed_mode=%t mode_transition=%q permit=%s",
			snapshot.StartupReady, snapshot.RouteAuthorityReady, snapshot.ManagedMode, snapshot.ModeTransition, permitKind,
		))
		return false, fmt.Errorf("the Leshy handover startup permit was already claimed by another invocation")
	}
	current.claimedInvocation = invocationID
	m.leshyStartupMu.Unlock()
	m.traceLeshyStartupGate(permit.attemptID, fmt.Sprintf(
		"ready=true reason=startup-permit-consumed startup_ready=%t route_authority_ready=%t managed_mode=%t mode_transition=%q permit=%s job_match=true invocation_match=true bind_on_peer=%t",
		snapshot.StartupReady, snapshot.RouteAuthorityReady, snapshot.ManagedMode, snapshot.ModeTransition,
		permitKind, permit.bindInvocationOnPeer,
	))
	return true, nil
}

// claimStartupLeshyPeer is called while leshyStartupMu is held, after the
// Linux gate has authenticated the ExecStartPre process and the durable permit
// has been revalidated. Normal ordered startup binds and claims both exact
// identities in this one critical section.
func claimStartupLeshyPeer(permit *leshyReloadPermit, invocationID, jobID string) (bool, error) {
	if permit == nil || !permit.startupRecovery {
		return false, fmt.Errorf("the startup recovery permit is missing")
	}
	if startupLeshyPeerDenialReason(permit, invocationID, jobID) != "" {
		return false, nil
	}
	if permit.expectedInvocationID == "" {
		permit.expectedInvocationID = invocationID
	}
	if permit.claimedInvocation != "" && permit.claimedInvocation != invocationID {
		return false, fmt.Errorf("the Leshy startup permit was already claimed by another invocation")
	}
	permit.claimedInvocation = invocationID
	return true, nil
}

func startupLeshyPeerDenialReason(permit *leshyReloadPermit, invocationID, jobID string) string {
	if permit == nil || !permit.startupRecovery {
		return "recovery-permit-unavailable"
	}
	if invocationID == "" || invocationID == permit.oldInvocationID {
		return "invocation-missing-or-stale"
	}
	if jobID == "" || permit.expectedJobID == "" || jobID != permit.expectedJobID {
		return "recovery-job-mismatch"
	}
	if permit.expectedInvocationID == "" && !permit.bindInvocationOnPeer {
		return "recovery-binding-unavailable"
	}
	if permit.expectedInvocationID != "" && invocationID != permit.expectedInvocationID {
		return "recovery-invocation-mismatch"
	}
	return ""
}

func (m *Manager) reloadLeshyForBypassHandover(ctx context.Context) error {
	if m.reloadHook != nil {
		return m.reloadHook(ctx)
	}
	m.mu.Lock()
	stateDir := m.stateDir
	m.mu.Unlock()
	if stateDir != "" {
		journal, exists, err := ReadProfileSwitchJournal(stateDir)
		if err != nil {
			return fmt.Errorf("read the durable operation before Leshy reload: %w", err)
		}
		if exists && journal.DrainReceipt != nil && journal.BypassHandover == nil {
			if journal.Operation != ProfileSwitchOperation ||
				journal.Intent != ProfileSwitchIntentDisconnectAll || journal.StopRequest == nil {
				return fmt.Errorf("receipt-only Leshy reload is not bound to a DisconnectAll successor")
			}
			return m.reloadLeshyForAllOffDrainReceipt(ctx)
		}
	}
	startupRecovery := !m.Snapshot().StartupReady
	permit, err := m.prepareLeshyReloadPermit(startupRecovery)
	if err != nil {
		return err
	}
	defer m.revokeLeshyReloadPermit(permit.attemptID)
	if startupRecovery {
		if err := platformReloadLeshyForStartupRecovery(ctx, permit, m.bindLeshyReloadPermit); err != nil {
			return err
		}
	} else {
		if err := config.ReloadLeshy(ctx); err != nil {
			return err
		}
	}
	if err := m.verifyLeshyReload(permit); err != nil {
		return err
	}
	return nil
}

func (m *Manager) reloadLeshyForAllOffDrainReceipt(ctx context.Context) error {
	if m.reloadHook != nil {
		return m.reloadHook(ctx)
	}
	startupRecovery := !m.Snapshot().StartupReady
	permit, err := m.prepareLeshyAllOffDrainReceiptReloadPermit(ctx)
	if err != nil {
		return err
	}
	defer m.revokeLeshyReloadPermit(permit.attemptID)
	if startupRecovery {
		if err := platformReloadLeshyForStartupRecovery(ctx, permit, m.bindLeshyReloadPermit); err != nil {
			return err
		}
	} else if err := config.ReloadLeshy(ctx); err != nil {
		return err
	}
	if err := m.verifyLeshyReload(permit); err != nil {
		return err
	}
	if err := m.validateLeshyStartupAllOffReloadPermit(ctx, permit); err != nil {
		return fmt.Errorf("re-prove the all-off drain receipt after Leshy reload: %w", err)
	}
	return nil
}

func (m *Manager) reloadLeshyForStartupAllOff(ctx context.Context) error {
	if m.reloadHook != nil {
		return m.reloadHook(ctx)
	}
	permit, err := m.prepareLeshyStartupAllOffReloadPermit(ctx)
	if err != nil {
		return err
	}
	defer m.revokeLeshyReloadPermit(permit.attemptID)
	var reloadErr error
	observer := m.startupLeshyObserver()
	if permit.bindInvocationOnPeer {
		// Bind to the exact normal start job captured before publishing the
		// permit. Its authenticated ExecStartPre peer binds the invocation and
		// consumes the permit; do not stop or replace a job already in flight.
		reloadErr = platformAwaitLeshyStartupRecovery(ctx, permit, m.bindLeshyReloadPermit, observer, m.authorizeLeshyStartup)
	} else if permit.oldInvocationID == "" {
		reloadErr = fmt.Errorf("all-off startup has no captured normal Leshy start job")
	} else if observer != nil {
		// An injected observer must never allow a startup test to mutate the
		// machine's real Leshy service.
		guard, ok := observer.(startupLeshyMutationGuard)
		if !ok {
			reloadErr = fmt.Errorf("injected Leshy startup observer has no service-mutation guard")
		} else {
			reloadErr = guard.RejectServiceMutation("restart")
		}
	} else {
		reloadErr = platformReloadLeshyForStartupRecovery(ctx, permit, m.bindLeshyReloadPermit)
	}
	if reloadErr != nil {
		return reloadErr
	}
	if err := m.verifyLeshyReload(permit); err != nil {
		return err
	}
	if err := m.validateLeshyStartupAllOffReloadPermit(ctx, permit); err != nil {
		return fmt.Errorf("re-prove the all-off startup policy after Leshy reload: %w", err)
	}
	return nil
}

func (m *Manager) prepareLeshyStartupAllOffReloadPermit(ctx context.Context) (*leshyReloadPermit, error) {
	return m.prepareLeshyAllOffReloadPermit(ctx, true)
}

func (m *Manager) prepareLeshyAllOffDrainReceiptReloadPermit(ctx context.Context) (*leshyReloadPermit, error) {
	return m.prepareLeshyAllOffReloadPermit(ctx, false)
}

func (m *Manager) prepareLeshyAllOffReloadPermit(ctx context.Context, startupOnly bool) (*leshyReloadPermit, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	snapshot := m.Snapshot()
	if (startupOnly && snapshot.StartupReady) || !snapshot.ManagedMode || snapshot.RouteAuthorityReady {
		return nil, fmt.Errorf("an all-off reload permit requires managed mode with route authority fenced")
	}

	m.mu.Lock()
	owner := m.startupBypassDrainOwner
	stateDir := m.stateDir
	committed := cloneCommittedManagedState(m.startupCommitted)
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	configPath := m.leshyConfigPath
	store := m.desiredStore
	selectedRoutes := m.selectedRoutes
	configuredBypassOwner := m.configuredBypassOwner
	desired := clonePersistedDesiredState(m.desiredStateLocked())
	policy := m.desiredDefaultPolicyProofStateLocked()
	transition := m.bypassTransition
	composition := m.compositionTransition
	composition.TargetDesired = clonePersistedDesiredState(composition.TargetDesired)
	compositionNeedsRestart := m.profileCompositionNeedsRestart
	handoverPending := len(m.bypassRecoveryOwners) != 0 || len(m.bypassHandoverBlockers) != 0
	managedRoles := make([]string, 0, len(m.managedSelectedRoles))
	for role, managed := range m.managedSelectedRoles {
		if managed {
			managedRoles = append(managedRoles, role)
		}
	}
	m.mu.Unlock()
	sort.Strings(managedRoles)

	if owner == "" && !startupOnly {
		owner = configuredBypassOwner
	}
	if owner == "" || configuredBypassOwner != owner || stateDir == "" || !committed.Managed ||
		committed.Marker == nil || activationID == "" || modeGeneration == 0 || selectedRoutes == nil {
		return nil, fmt.Errorf("the all-off startup permit lacks a current managed owner, marker or route manager")
	}
	if configPath == "" {
		configPath = config.DefaultLeshyConfigPath()
	}
	if store == nil {
		return nil, fmt.Errorf("the all-off startup permit has no durable desired-state store")
	}
	if !desiredStateAllOff(desired) || !policy.AllOff || policy.EffectiveOwner != config.BypassDirect ||
		policy.ConfiguredDefault != owner || policy.DormantOwner != owner {
		return nil, fmt.Errorf("the in-memory desired/default policy is not the expected all-off state")
	}
	if compositionNeedsRestart {
		return nil, fmt.Errorf("the all-off startup permit is blocked by an unproved profile composition rollback")
	}
	durableDesired, err := store.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("load durable desired state for the all-off startup permit: %w", err)
	}
	durableDesired = clonePersistedDesiredState(durableDesired)
	if !desiredStateAllOff(durableDesired) || !desiredStateAllOff(desired) {
		return nil, fmt.Errorf("durable desired state does not match the in-memory all-off policy")
	}
	if !persistedDesiredStatesEqual(durableDesired, desired) {
		// A role promoted by an earlier start may be missing from the durable
		// state. Disabled as every all-off role must be, it does not weaken
		// the drain: the durable state is completed with it.
		repaired, ok := allOffDurableDesiredReconciled(durableDesired, desired)
		if !ok {
			return nil, fmt.Errorf("durable desired state does not match the in-memory all-off policy")
		}
		if err := store.Save(ctx, repaired); err != nil {
			return nil, fmt.Errorf("complete the durable desired state for the all-off startup permit: %w", err)
		}
		durableDesired = repaired
	}
	configuredOwner, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil {
		return nil, fmt.Errorf("read the configured bypass owner for all-off startup: %w", err)
	}
	if configuredOwner != owner {
		return nil, fmt.Errorf("configured bypass owner changed from the dormant startup owner")
	}

	currentCommitted, err := m.LoadCommittedManagedState()
	if err != nil {
		return nil, fmt.Errorf("re-read the current managed marker for all-off startup: %w", err)
	}
	if !sameCommittedManagedState(committed, currentCommitted) || currentCommitted.Marker == nil ||
		currentCommitted.Marker.ActivationID != activationID || currentCommitted.Marker.ModeGeneration != modeGeneration {
		return nil, fmt.Errorf("the current managed marker no longer matches startup state")
	}
	markerPath := m.managedMarkerPath()
	if markerPath == "" {
		return nil, fmt.Errorf("the all-off startup permit has no managed marker path")
	}
	markerSHA256, err := fileSHA256(markerPath)
	if err != nil {
		return nil, fmt.Errorf("hash the current managed marker: %w", err)
	}

	journalDir, err := selectedRoutes.handoverJournalDir()
	if err != nil {
		return nil, fmt.Errorf("resolve the all-off startup journal: %w", err)
	}
	journal, journalExists, err := ReadProfileSwitchJournal(journalDir)
	if err != nil {
		return nil, fmt.Errorf("read the all-off startup journal: %w", err)
	}
	pendingStopRequestJournal := false
	if journalExists && journal.BypassHandover == nil && journal.DrainReceipt == nil {
		if err := m.validateStartupAllOffStopRequestJournal(ctx, journal, activationID, modeGeneration); err != nil {
			return nil, fmt.Errorf("validate the pending StopRequest for all-off reload: %w", err)
		}
		pendingStopRequestJournal = true
	}
	permitRevision, err := validateStartupAllOffJournal(journal, journalExists, durableDesired, owner, activationID, modeGeneration)
	if err != nil {
		return nil, err
	}
	if journal.DrainReceipt != nil {
		if err := validateDisconnectAllDrainReceiptBinding(journal, owner, activationID, modeGeneration); err != nil {
			return nil, err
		}
	}
	if err := validateLeshyAllOffCompositionTransition(
		composition, compositionNeedsRestart, journal, journalExists, durableDesired,
		owner, activationID, modeGeneration, composition.Active, composition.ID,
	); err != nil {
		return nil, fmt.Errorf("validate the all-off composition transition: %w", err)
	}
	if !startupOnly && (!journalExists || journal.DrainReceipt == nil || journal.BypassHandover != nil) {
		return nil, fmt.Errorf("a receipt-only reload requires the durable DisconnectAll successor")
	}
	if journalExists {
		if pendingStopRequestJournal {
			if transition.Active || handoverPending {
				return nil, fmt.Errorf("the matching pending StopRequest still has a live bypass handover")
			}
		} else if !transition.Active || transition.OperationID != journal.ID || transition.From != owner ||
			transition.To != config.BypassDirect || transition.ActivationID != activationID {
			return nil, fmt.Errorf("the live all-off handover does not match its durable journal")
		}
	} else if transition.Active || handoverPending {
		return nil, fmt.Errorf("an all-off startup permit cannot be issued while a handover is pending")
	}
	if err := verifyStartupAllOffReloadRouteProof(ctx, selectedRoutes, journal, journalExists, managedRoles, activationID, modeGeneration); err != nil {
		return nil, fmt.Errorf("prove all-off bypass rows, parks and checkpoints absent: %w", err)
	}

	zones, err := config.ReadLeshyZones(configPath)
	if err != nil {
		return nil, fmt.Errorf("read the generated Leshy zones for all-off startup: %w", err)
	}
	if err := verifyNoSyntheticBypassZone(zones); err != nil {
		return nil, err
	}
	configFileIdentity, err := m.readStartupFileIdentity(configPath)
	if err != nil {
		return nil, fmt.Errorf("identify the effective-direct Leshy configuration: %w", err)
	}
	policyFingerprint, err := m.leshyPolicyFingerprintLocked()
	if err != nil {
		return nil, fmt.Errorf("fingerprint the all-off startup Leshy policy: %w", err)
	}
	service, err := m.readStartupLeshyServiceIdentity()
	if err != nil {
		return nil, fmt.Errorf("read the Leshy service identity before the all-off reload: %w", err)
	}
	if service.BinaryPath == "" || service.ConfigPath != configPath {
		return nil, fmt.Errorf("the Leshy service identity does not match the generated all-off configuration")
	}
	if err := validateStartupLeshyExecStart(service, nil); err != nil {
		return nil, err
	}
	oldInvocationID := service.InvocationID
	expectedJobID := ""
	bindInvocationOnPeer := false
	startupRecovery := !snapshot.StartupReady
	if startupRecovery {
		jobID, jobType, jobActive, jobErr := m.readStartupLeshyUnitJob()
		if jobErr != nil {
			return nil, fmt.Errorf("read the Leshy unit job before all-off startup: %w", jobErr)
		}
		oldInvocationID, expectedJobID, bindInvocationOnPeer, err = startupRecoveryPermitIdentity(
			service, jobID, jobType, jobActive,
		)
		if err != nil {
			return nil, fmt.Errorf("classify the Leshy startup invocation: %w", err)
		}
	}
	binaryFileIdentity, err := m.readStartupFileIdentity(service.BinaryPath)
	if err != nil {
		return nil, fmt.Errorf("identify the Leshy executable for all-off startup: %w", err)
	}
	attemptID, err := NewProfileSwitchID()
	if err != nil {
		return nil, err
	}
	permitKind := leshyReloadPermitStartupAllOff
	if !startupOnly {
		permitKind = leshyReloadPermitAllOffDrainReceipt
	}
	var stopRequestID string
	var drainReceipt *BypassDrainReceipt
	if journal.StopRequest != nil {
		stopRequestID = journal.StopRequest.ID
	}
	if journal.DrainReceipt != nil {
		receiptCopy := *journal.DrainReceipt
		receiptCopy.Hold.Entries = append([]routing.SelectedRouteHandoverHoldEntry(nil), journal.DrainReceipt.Hold.Entries...)
		receiptCopy.CheckpointWitnesses = append([]BypassDrainCheckpointWitness(nil), journal.DrainReceipt.CheckpointWitnesses...)
		drainReceipt = &receiptCopy
	}
	permit := &leshyReloadPermit{
		kind: permitKind, attemptID: attemptID, stateDir: journalDir,
		journalID: journal.ID, journalPhase: journal.Phase, journalPermitRevision: permitRevision,
		stopRequestID: stopRequestID, drainReceipt: drainReceipt,
		compositionTransitionActive: composition.Active, compositionTransitionID: composition.ID,
		sourceRole: owner, targetMode: config.BypassDirect, configuredOwner: owner,
		desired: durableDesired, marker: *currentCommitted.Marker, markerSHA256: markerSHA256,
		managedRoles: append([]string(nil), managedRoles...), activationID: activationID,
		modeGeneration: modeGeneration, configPath: configPath,
		configSHA256: configFileIdentity.SHA256, policyFingerprint: policyFingerprint,
		configFileIdentity: configFileIdentity,
		binaryPath:         service.BinaryPath, binarySHA256: binaryFileIdentity.SHA256,
		binaryFileIdentity: binaryFileIdentity, execStartArgs: append([]string(nil), service.ExecStartArgs...),
		oldInvocationID: oldInvocationID, startupRecovery: startupRecovery,
		bindInvocationOnPeer: bindInvocationOnPeer, expectedJobID: expectedJobID,
		expiresAt: time.Now().Add(leshyReloadPermitLifetime),
	}
	permit.marker.ManagedZones = append([]string(nil), currentCommitted.Marker.ManagedZones...)
	if err := m.validateLeshyStartupAllOffReloadPermit(ctx, permit); err != nil {
		return nil, fmt.Errorf("validate the all-off startup permit before publishing it: %w", err)
	}

	m.leshyStartupMu.Lock()
	defer m.leshyStartupMu.Unlock()
	if m.leshyReloadPermit != nil && time.Now().Before(m.leshyReloadPermit.expiresAt) {
		return nil, fmt.Errorf("another Leshy startup permit is still active")
	}
	m.leshyReloadPermit = permit
	return permit, nil
}

func (m *Manager) validateLeshyStartupAllOffReloadPermit(ctx context.Context, permit *leshyReloadPermit) error {
	if permit == nil || (permit.kind != leshyReloadPermitStartupAllOff && permit.kind != leshyReloadPermitAllOffDrainReceipt) {
		return fmt.Errorf("the all-off reload permit is missing or has the wrong kind")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	snapshot := m.Snapshot()
	if (permit.kind == leshyReloadPermitStartupAllOff && snapshot.StartupReady) ||
		!snapshot.ManagedMode || snapshot.RouteAuthorityReady {
		return fmt.Errorf("managed mode or route fencing changed during the all-off reload")
	}

	m.mu.Lock()
	owner := m.startupBypassDrainOwner
	stateDir := m.stateDir
	committed := cloneCommittedManagedState(m.startupCommitted)
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	store := m.desiredStore
	selectedRoutes := m.selectedRoutes
	configuredBypassOwner := m.configuredBypassOwner
	desired := clonePersistedDesiredState(m.desiredStateLocked())
	policy := m.desiredDefaultPolicyProofStateLocked()
	transition := m.bypassTransition
	composition := m.compositionTransition
	composition.TargetDesired = clonePersistedDesiredState(composition.TargetDesired)
	compositionNeedsRestart := m.profileCompositionNeedsRestart
	handoverPending := len(m.bypassRecoveryOwners) != 0 || len(m.bypassHandoverBlockers) != 0
	managedRoles := make([]string, 0, len(m.managedSelectedRoles))
	for role, managed := range m.managedSelectedRoles {
		if managed {
			managedRoles = append(managedRoles, role)
		}
	}
	m.mu.Unlock()
	sort.Strings(managedRoles)
	if owner == "" && permit.kind == leshyReloadPermitAllOffDrainReceipt {
		owner = configuredBypassOwner
	}
	if owner != permit.sourceRole || configuredBypassOwner != permit.configuredOwner ||
		configuredBypassOwner != owner || stateDir == "" || !committed.Managed || committed.Marker == nil ||
		activationID != permit.activationID || modeGeneration != permit.modeGeneration || selectedRoutes == nil ||
		!equalStrings(managedRoles, permit.managedRoles) {
		return fmt.Errorf("the managed owner, activation or startup role set changed during all-off reload")
	}
	if !desiredStateAllOff(desired) || !persistedDesiredStatesEqual(desired, permit.desired) ||
		!policy.AllOff || policy.EffectiveOwner != config.BypassDirect ||
		policy.ConfiguredDefault != owner || policy.DormantOwner != owner {
		return fmt.Errorf("the durable or in-memory desired/default policy changed during all-off reload")
	}
	if store == nil {
		return fmt.Errorf("the durable desired-state store disappeared during all-off reload")
	}
	durableDesired, err := store.Load(ctx)
	if err != nil {
		return fmt.Errorf("re-read durable desired state during all-off reload: %w", err)
	}
	durableDesired = clonePersistedDesiredState(durableDesired)
	if !desiredStateAllOff(durableDesired) || !persistedDesiredStatesEqual(durableDesired, permit.desired) {
		return fmt.Errorf("the durable desired state is no longer the permitted all-off state")
	}
	configuredOwner, err := config.ReadBypassModeStrict(m.bypassPath())
	if err != nil || configuredOwner != permit.configuredOwner {
		return fmt.Errorf("the configured bypass owner changed or became unreadable during all-off reload")
	}

	currentCommitted, err := m.LoadCommittedManagedState()
	if err != nil {
		return fmt.Errorf("re-read the managed marker during all-off reload: %w", err)
	}
	if !sameCommittedManagedState(committed, currentCommitted) || currentCommitted.Marker == nil ||
		!sameManagedMarker(permit.marker, *currentCommitted.Marker) {
		return fmt.Errorf("the committed managed marker changed during all-off reload")
	}
	markerSHA256, err := fileSHA256(m.managedMarkerPath())
	if err != nil {
		return fmt.Errorf("re-read managed marker bytes during all-off reload: %w", err)
	}
	if err := validateStartupAllOffMarker(permit.marker, *currentCommitted.Marker, permit.markerSHA256, markerSHA256); err != nil {
		return err
	}

	journal, journalExists, err := ReadProfileSwitchJournal(permit.stateDir)
	if err != nil {
		return fmt.Errorf("re-read the all-off handover journal: %w", err)
	}
	pendingStopRequestJournal := false
	if journalExists && journal.BypassHandover == nil && journal.DrainReceipt == nil {
		if err := m.validateStartupAllOffStopRequestJournal(ctx, journal, activationID, modeGeneration); err != nil {
			return fmt.Errorf("revalidate the pending StopRequest for all-off reload: %w", err)
		}
		pendingStopRequestJournal = true
	}
	permitRevision, err := validateStartupAllOffJournal(journal, journalExists, durableDesired, owner, activationID, modeGeneration)
	if err != nil {
		return err
	}
	if journal.ID != permit.journalID || journal.Phase != permit.journalPhase || permitRevision != permit.journalPermitRevision ||
		(journal.StopRequest != nil && journal.StopRequest.ID != permit.stopRequestID) ||
		(permit.stopRequestID != "" && journal.StopRequest == nil) {
		return fmt.Errorf("the all-off handover journal identity or revision changed during reload")
	}
	if permit.drainReceipt != nil {
		if journal.DrainReceipt == nil || !reflect.DeepEqual(journal.DrainReceipt, permit.drainReceipt) ||
			journal.StopRequest == nil || journal.StopRequest.ID != permit.stopRequestID ||
			journal.StopRequest.SwitchID != journal.ID {
			return fmt.Errorf("the durable all-off stop request or drain receipt changed during reload")
		}
	}
	if permit.kind == leshyReloadPermitAllOffDrainReceipt &&
		(journal.BypassHandover != nil || journal.DrainReceipt == nil || journal.StopRequest == nil) {
		return fmt.Errorf("the receipt-only DisconnectAll successor changed during Leshy reload")
	}
	if err := validateLeshyAllOffCompositionTransition(
		composition, compositionNeedsRestart, journal, journalExists, durableDesired,
		owner, activationID, modeGeneration, permit.compositionTransitionActive, permit.compositionTransitionID,
	); err != nil {
		return fmt.Errorf("the all-off composition transition changed during Leshy reload: %w", err)
	}
	if journalExists {
		if pendingStopRequestJournal {
			if transition.Active || handoverPending {
				return fmt.Errorf("the matching pending StopRequest regained a live bypass handover")
			}
		} else if !transition.Active || transition.OperationID != journal.ID || transition.From != owner ||
			transition.To != config.BypassDirect || transition.ActivationID != activationID {
			return fmt.Errorf("the live all-off handover no longer matches its durable journal")
		}
	} else {
		if transition.Active || handoverPending {
			return fmt.Errorf("a handover appeared during an all-off reload without a journal")
		}
	}
	if err := verifyStartupAllOffReloadRouteProof(ctx, selectedRoutes, journal, journalExists, managedRoles, activationID, modeGeneration); err != nil {
		return fmt.Errorf("the all-off route or checkpoint proof changed during reload: %w", err)
	}

	zones, err := config.ReadLeshyZones(permit.configPath)
	if err != nil {
		return fmt.Errorf("re-read generated Leshy zones during all-off reload: %w", err)
	}
	configFileIdentity, err := m.readStartupFileIdentity(permit.configPath)
	if err != nil {
		return fmt.Errorf("re-identify the effective-direct Leshy configuration: %w", err)
	}
	if err := validateStartupAllOffConfig(zones, permit.configSHA256, configFileIdentity.SHA256); err != nil {
		return err
	}
	binaryFileIdentity, err := m.readStartupFileIdentity(permit.binaryPath)
	if err != nil || binaryFileIdentity != permit.binaryFileIdentity {
		return fmt.Errorf("the Leshy executable changed during all-off reload")
	}
	if configFileIdentity != permit.configFileIdentity {
		return fmt.Errorf("the Leshy configuration file identity changed during all-off reload")
	}
	if err := m.validateStartupLeshyExecutionAndFiles(permit); err != nil {
		return err
	}
	return nil
}

func verifyStartupAllOffReloadRouteProof(
	ctx context.Context,
	selectedRoutes *SelectedRouteManager,
	journal ProfileSwitchJournal,
	journalExists bool,
	managedRoles []string,
	activationID string,
	modeGeneration uint64,
) error {
	if journalExists {
		if journal.DrainReceipt != nil {
			return selectedRoutes.verifyBypassDrainReceipt(ctx, journal, managedRoles, activationID, modeGeneration)
		}
		if journal.BypassHandover == nil {
			request := journal.StopRequest
			if journal.Operation != ProfileSwitchOperation || journal.Intent != ProfileSwitchIntentDisconnectAll ||
				journal.Phase != ProfileSwitchBypassInProgress || request == nil || request.Intent != "all_off" ||
				request.SwitchID != journal.ID || request.ActivationID != activationID || request.ModeGeneration != modeGeneration ||
				!desiredStateAllOff(journal.TargetDesired) {
				return fmt.Errorf("an unrelated profile operation cannot authorize the all-off route proof")
			}
			return selectedRoutes.verifyStartupAllOffBypassAbsence(ctx, managedRoles, activationID, modeGeneration)
		}
		return selectedRoutes.verifyBypassHandoverDrained(ctx, *journal.BypassHandover)
	}
	return selectedRoutes.verifyStartupAllOffBypassAbsence(ctx, managedRoles, activationID, modeGeneration)
}

func validateStartupAllOffJournal(journal ProfileSwitchJournal, exists bool, desired PersistedDesiredState, owner, activationID string, modeGeneration uint64) (uint64, error) {
	if !desiredStateAllOff(desired) {
		return 0, fmt.Errorf("an all-off startup permit requires normalized desired state with every role disabled")
	}
	if !exists {
		return 0, nil
	}
	if journal.ID == "" || journal.Operation != ProfileSwitchOperation ||
		journal.Intent != ProfileSwitchIntentDisconnectAll || journal.FromDefault != owner ||
		journal.ToDefault != config.BypassDirect || journal.ConfiguredDefault != owner ||
		!desiredStateAllOff(journal.TargetDesired) || !persistedDesiredStatesEqual(journal.TargetDesired, desired) {
		return 0, fmt.Errorf("the durable journal does not prove the expected all-off bypass operation")
	}
	if journal.BypassHandover == nil && journal.DrainReceipt == nil {
		request := journal.StopRequest
		if journal.Phase != ProfileSwitchBypassInProgress || request == nil || request.Intent != "all_off" ||
			request.SwitchID != journal.ID || request.ActivationID != activationID || request.ModeGeneration != modeGeneration {
			return 0, fmt.Errorf("the durable journal has no matching pending StopRequest for the all-off proof")
		}
		return 0, nil
	}
	if journal.DrainReceipt != nil {
		if err := validateDisconnectAllDrainReceiptBinding(journal, owner, activationID, modeGeneration); err != nil {
			return 0, fmt.Errorf("the durable all-off drain receipt identity is not proven: %w", err)
		}
		return journal.DrainReceipt.Hold.Revision, nil
	}
	handover := journal.BypassHandover
	if handover.SourceRole != owner || handover.TargetKind != routing.HandoverTargetDirect ||
		handover.TargetRole != "" || handover.ActivationID != activationID ||
		handover.ModeGeneration != modeGeneration || handover.PermitRevision == 0 ||
		handover.Outcome != BypassHandoverOutcomeDrainedAllOff {
		return 0, fmt.Errorf("the durable all-off handover identity or drained outcome is not proven")
	}
	return handover.PermitRevision, nil
}

func validateLeshyAllOffCompositionTransition(
	transition compositionTransition,
	compositionNeedsRestart bool,
	journal ProfileSwitchJournal,
	journalExists bool,
	desired PersistedDesiredState,
	owner string,
	activationID string,
	modeGeneration uint64,
	expectedActive bool,
	expectedID string,
) error {
	if compositionNeedsRestart {
		return fmt.Errorf("a profile composition rollback still requires restart recovery")
	}
	if transition.Active != expectedActive || transition.ID != expectedID {
		return fmt.Errorf("the composition transition token changed")
	}
	if !transition.Active {
		if transition.ID != "" || transition.Kind != "" || transition.Intent != "" ||
			transition.From != "" || transition.To != "" || transition.FromDefault != "" || transition.ToDefault != "" {
			return fmt.Errorf("an inactive composition transition retains ambiguous ownership")
		}
		return nil
	}
	if !journalExists || expectedID == "" || expectedID != journal.ID || journal.DrainReceipt == nil ||
		journal.StopRequest == nil || journal.Intent != ProfileSwitchIntentDisconnectAll ||
		!desiredStateAllOff(desired) || !persistedDesiredStatesEqual(journal.TargetDesired, desired) {
		return fmt.Errorf("an active composition transition has no matching receipt-backed DisconnectAll journal")
	}
	if err := validateDisconnectAllDrainReceiptBinding(journal, owner, activationID, modeGeneration); err != nil {
		return fmt.Errorf("the DisconnectAll receipt does not bind this composition transition: %w", err)
	}
	if transition.Kind != ProfileSwitchIntentDisconnectAll || transition.Intent != ProfileSwitchIntentDisconnectAll ||
		transition.From != desired.ActiveProfile || transition.To != desired.ActiveProfile ||
		transition.FromDefault != owner || transition.ToDefault != config.BypassDirect ||
		!desiredStateAllOff(transition.TargetDesired) || !persistedDesiredStatesEqual(transition.TargetDesired, desired) {
		return fmt.Errorf("the active composition transition does not match the receipt's DisconnectAll intent")
	}
	return nil
}

func verifyNoSyntheticBypassZone(zones []config.LeshyZone) error {
	for _, zone := range zones {
		if zone.Name == config.BypassList {
			return fmt.Errorf("the generated all-off Leshy config still contains the synthetic bypass catch-all")
		}
	}
	return nil
}

func validateStartupAllOffMarker(expected, current managedModeMarker, expectedSHA256, currentSHA256 [sha256.Size]byte) error {
	if !sameManagedMarker(expected, current) {
		return fmt.Errorf("the committed managed marker changed during all-off reload")
	}
	if expectedSHA256 != currentSHA256 {
		return fmt.Errorf("the managed marker bytes changed during all-off reload")
	}
	return nil
}

func validateStartupAllOffConfig(zones []config.LeshyZone, expectedSHA256, currentSHA256 [sha256.Size]byte) error {
	if err := verifyNoSyntheticBypassZone(zones); err != nil {
		return err
	}
	if expectedSHA256 != currentSHA256 {
		return fmt.Errorf("the effective-direct Leshy configuration changed during all-off reload")
	}
	return nil
}

func cloneCommittedManagedState(state committedManagedState) committedManagedState {
	if state.Marker != nil {
		marker := *state.Marker
		marker.ManagedZones = append([]string(nil), state.Marker.ManagedZones...)
		state.Marker = &marker
	}
	return state
}

func sameCommittedManagedState(left, right committedManagedState) bool {
	if left.Managed != right.Managed || left.Generation != right.Generation {
		return false
	}
	if left.Marker == nil || right.Marker == nil {
		return left.Marker == nil && right.Marker == nil
	}
	return sameManagedMarker(*left.Marker, *right.Marker)
}

func sameManagedMarker(left, right managedModeMarker) bool {
	return reflect.DeepEqual(left, right)
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func (m *Manager) prepareLeshyReloadPermit(startupRecovery bool) (*leshyReloadPermit, error) {
	snapshot := m.Snapshot()
	if snapshot.StartupReady == startupRecovery || !snapshot.ManagedMode || snapshot.RouteAuthorityReady {
		return nil, fmt.Errorf("a handover permit requires managed startup with route authority fenced")
	}
	m.mu.Lock()
	transition := m.bypassTransition
	stateDir := m.stateDir
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	configPath := m.leshyConfigPath
	m.mu.Unlock()
	if !transition.Active || stateDir == "" || activationID == "" || modeGeneration == 0 {
		return nil, fmt.Errorf("a Leshy reload permit requires an active managed owner handover")
	}
	if configPath == "" {
		configPath = config.DefaultLeshyConfigPath()
	}
	journal, exists, err := ReadProfileSwitchJournal(stateDir)
	if err != nil {
		return nil, fmt.Errorf("read the durable bypass handover before Leshy reload: %w", err)
	}
	if !exists || journal.ID != transition.OperationID || journal.BypassHandover == nil {
		return nil, fmt.Errorf("the active owner handover has no matching durable journal")
	}
	handover := journal.BypassHandover
	target := handover.TargetRole
	if target == "" {
		target = config.BypassDirect
	}
	if handover.SourceRole != transition.From || target != transition.To ||
		handover.ActivationID != activationID || handover.ModeGeneration != modeGeneration ||
		handover.Outcome != "" {
		return nil, fmt.Errorf("the durable handover identity does not match the active owner transition")
	}
	configFileIdentity, err := m.readStartupFileIdentity(configPath)
	if err != nil {
		return nil, fmt.Errorf("identify the generated Leshy configuration: %w", err)
	}
	policyFingerprint, err := m.leshyPolicyFingerprintLocked()
	if err != nil {
		return nil, fmt.Errorf("fingerprint the managed Leshy policy: %w", err)
	}
	service, err := readLeshyServiceIdentity()
	if err != nil {
		return nil, fmt.Errorf("read the Leshy service identity before reload: %w", err)
	}
	if service.InvocationID == "" || service.BinaryPath == "" || service.ConfigPath != configPath {
		return nil, fmt.Errorf("the Leshy service identity does not match the generated configuration")
	}
	if err := validateStartupLeshyExecStart(service, nil); err != nil {
		return nil, err
	}
	binaryFileIdentity, err := m.readStartupFileIdentity(service.BinaryPath)
	if err != nil {
		return nil, fmt.Errorf("identify the Leshy executable: %w", err)
	}
	attemptID, err := NewProfileSwitchID()
	if err != nil {
		return nil, err
	}
	permit := &leshyReloadPermit{
		kind:      leshyReloadPermitBypassHandover,
		attemptID: attemptID, stateDir: stateDir, journalID: journal.ID,
		journalPhase: journal.Phase, sourceRole: handover.SourceRole,
		targetMode: target, activationID: activationID,
		modeGeneration: modeGeneration, configPath: configPath,
		configSHA256: configFileIdentity.SHA256, policyFingerprint: policyFingerprint,
		configFileIdentity: configFileIdentity,
		binaryPath:         service.BinaryPath, binarySHA256: binaryFileIdentity.SHA256,
		binaryFileIdentity: binaryFileIdentity, execStartArgs: append([]string(nil), service.ExecStartArgs...),
		oldInvocationID: service.InvocationID,
		startupRecovery: startupRecovery,
		expiresAt:       time.Now().Add(leshyReloadPermitLifetime),
	}
	m.leshyStartupMu.Lock()
	defer m.leshyStartupMu.Unlock()
	if m.leshyReloadPermit != nil && time.Now().Before(m.leshyReloadPermit.expiresAt) {
		return nil, fmt.Errorf("another Leshy startup permit is still active")
	}
	m.leshyReloadPermit = permit
	return permit, nil
}

func (m *Manager) bindLeshyReloadPermit(attemptID, invocationID, jobID string) error {
	if invocationID == "" || jobID == "" {
		return fmt.Errorf("cannot bind a Leshy startup permit without a systemd invocation and start job")
	}
	m.leshyStartupMu.Lock()
	defer m.leshyStartupMu.Unlock()
	permit := m.leshyReloadPermit
	if permit == nil || permit.attemptID != attemptID || !permit.startupRecovery || time.Now().After(permit.expiresAt) {
		return fmt.Errorf("the startup recovery permit is missing, expired or belongs to another attempt")
	}
	if permit.bindInvocationOnPeer {
		return fmt.Errorf("the normal Leshy start job must bind its invocation through the authenticated ExecStartPre peer")
	}
	if invocationID == permit.oldInvocationID {
		return fmt.Errorf("startup recovery did not create a new Leshy systemd invocation")
	}
	if permit.expectedJobID != "" && permit.expectedJobID != jobID {
		return fmt.Errorf("the startup recovery permit is already bound to another start job")
	}
	if permit.expectedInvocationID != "" && permit.expectedInvocationID != invocationID {
		return fmt.Errorf("the startup recovery permit is already bound to another invocation")
	}
	permit.expectedInvocationID = invocationID
	permit.expectedJobID = jobID
	return nil
}

func (m *Manager) validateLeshyReloadPermit(permit *leshyReloadPermit) error {
	if permit != nil && permit.kind == leshyReloadPermitBypassOwnerWithoutRecords {
		return m.validateBypassOwnerWithoutRecordsReloadPermit(permit)
	}
	if permit != nil && permit.kind == leshyReloadPermitManagedRoleRetirement {
		if err := m.validateManagedRoleRetirementReloadPermit(context.Background(), permit); err != nil {
			return err
		}
		return m.validateStartupLeshyExecutionAndFiles(permit)
	}
	if permit != nil && (permit.kind == leshyReloadPermitProfileDefaultForward ||
		permit.kind == leshyReloadPermitProfileDefaultRollback) {
		return m.validateProfileDefaultReloadPermit(context.Background(), permit)
	}
	if permit != nil && permit.kind == leshyReloadPermitDirectOwnerConnectRole {
		return m.validateDirectOwnerConnectRoleReloadPermit(context.Background(), permit)
	}
	if permit != nil && permit.kind == leshyReloadPermitDirectOwnerConnectAllPromotion {
		return m.validateConnectAllPromotionReloadPermit(context.Background(), permit)
	}
	if permit != nil && (permit.kind == leshyReloadPermitStartupAllOff || permit.kind == leshyReloadPermitAllOffDrainReceipt) {
		return m.validateLeshyStartupAllOffReloadPermit(context.Background(), permit)
	}
	journal, exists, err := ReadProfileSwitchJournal(permit.stateDir)
	if err != nil {
		return fmt.Errorf("re-read the durable bypass handover: %w", err)
	}
	if !exists || journal.ID != permit.journalID || journal.Phase != permit.journalPhase || journal.BypassHandover == nil {
		return fmt.Errorf("the durable bypass handover changed during Leshy startup")
	}
	handover := journal.BypassHandover
	target := handover.TargetRole
	if target == "" {
		target = config.BypassDirect
	}
	m.mu.Lock()
	transition := m.bypassTransition
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	m.mu.Unlock()
	if !transition.Active || transition.OperationID != permit.journalID ||
		transition.From != permit.sourceRole || transition.To != permit.targetMode ||
		activationID != permit.activationID || modeGeneration != permit.modeGeneration ||
		handover.SourceRole != permit.sourceRole || target != permit.targetMode ||
		handover.ActivationID != permit.activationID || handover.ModeGeneration != permit.modeGeneration ||
		handover.Outcome != "" {
		return fmt.Errorf("the live owner handover no longer matches its Leshy startup permit")
	}
	return m.validateStartupLeshyExecutionAndFiles(permit)
}

func (m *Manager) verifyLeshyReload(permit *leshyReloadPermit) error {
	m.leshyStartupMu.Lock()
	claimedInvocation := ""
	if m.leshyReloadPermit != nil && m.leshyReloadPermit.attemptID == permit.attemptID {
		claimedInvocation = m.leshyReloadPermit.claimedInvocation
	}
	m.leshyStartupMu.Unlock()
	if claimedInvocation == "" {
		return fmt.Errorf("Leshy restarted without consuming the handover startup permit")
	}
	if permit.startupRecovery && claimedInvocation != permit.expectedInvocationID {
		return fmt.Errorf("Leshy consumed a startup recovery permit from an unexpected invocation")
	}
	service, err := m.readStartupLeshyServiceIdentity()
	if err != nil {
		return fmt.Errorf("verify the restarted Leshy service: %w", err)
	}
	if service.InvocationID != claimedInvocation || service.InvocationID == permit.oldInvocationID ||
		service.ActiveState != "active" || service.MainPID <= 0 ||
		service.BinaryPath != permit.binaryPath || service.ConfigPath != permit.configPath {
		return fmt.Errorf("the restarted Leshy invocation does not match the authorized service identity")
	}
	if err := validateStartupLeshyExecStart(service, permit.execStartArgs); err != nil {
		return err
	}
	process, err := m.readStartupLeshyProcessIdentity(service.MainPID)
	if err != nil {
		return fmt.Errorf("read the restarted Leshy process identity: %w", err)
	}
	if err := validateStartupLeshyProcessIdentity(process, service); err != nil {
		return err
	}
	serviceAfter, err := m.readStartupLeshyServiceIdentity()
	if err != nil || !sameStartupLeshyServiceIdentity(service, serviceAfter) {
		return fmt.Errorf("the Leshy systemd invocation changed during final startup verification")
	}
	processAfter, err := m.readStartupLeshyProcessIdentity(service.MainPID)
	if err != nil || !sameStartupProcessIdentity(process, processAfter) {
		return fmt.Errorf("the Leshy process identity changed during final startup verification")
	}
	if err := m.validateStartupLeshyExecutionAndFiles(permit); err != nil {
		return err
	}
	if permit.startupRecovery && permit.policyFingerprint != ([sha256.Size]byte{}) {
		fingerprint, fingerprintErr := m.leshyPolicyFingerprintLocked()
		policy, policyErr := m.captureLeshyRenderPolicyLocked(nil)
		var configDigest [sha256.Size]byte
		if policyErr == nil {
			if rendered, renderErr := m.renderLeshyConfig(policy); renderErr == nil {
				configDigest = sha256.Sum256(rendered)
			} else {
				policyErr = renderErr
			}
		}
		if fingerprintErr == nil && policyErr == nil && fingerprint == permit.policyFingerprint && configDigest == permit.configSHA256 {
			receipt := &verifiedLeshyStartupPolicyProof{
				InvocationID:      claimedInvocation,
				ConfigSHA256:      permit.configSHA256,
				PolicyFingerprint: permit.policyFingerprint,
				Process:           processAfter,
			}
			m.leshyStartupMu.Lock()
			m.verifiedLeshyStartupPolicyProof = receipt
			m.leshyStartupMu.Unlock()
		}
	}
	return nil
}

func (m *Manager) revokeLeshyReloadPermit(attemptID string) {
	m.leshyStartupMu.Lock()
	defer m.leshyStartupMu.Unlock()
	if m.leshyReloadPermit != nil && m.leshyReloadPermit.attemptID == attemptID {
		m.leshyReloadPermit = nil
	}
}

func fileSHA256(path string) ([sha256.Size]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(data), nil
}

func readLeshyServiceIdentity() (leshyServiceIdentity, error) {
	return platformReadLeshyServiceIdentity()
}

func verifyLeshyProcessIdentity(pid int, binaryPath, configPath string) error {
	return platformVerifyLeshyProcessIdentity(pid, binaryPath, configPath)
}
