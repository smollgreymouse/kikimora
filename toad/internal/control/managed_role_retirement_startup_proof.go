package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"time"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
)

type leshyPolicyFingerprintInput struct {
	RenderPolicy  leshyRenderPolicy
	DesiredPolicy desiredDefaultPolicyProofState
	Defaults      map[string]string
	Profiles      map[string][]string
	Priorities    map[string]int
}

type verifiedLeshyStartupPolicyProof struct {
	InvocationID      string
	ConfigSHA256      [sha256.Size]byte
	PolicyFingerprint [sha256.Size]byte
	Process           StartupLeshyProcessIdentity
}

// leshyPolicyFingerprintLocked binds the in-memory source-policy and
// desired/default inputs used by one generated Leshy configuration. The caller
// holds policyMu so the maps and files form one committed policy snapshot.
func (m *Manager) leshyPolicyFingerprintLocked() ([sha256.Size]byte, error) {
	policy, err := m.captureLeshyRenderPolicyLocked(nil)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	m.mu.Lock()
	input := leshyPolicyFingerprintInput{
		RenderPolicy:  policy,
		DesiredPolicy: m.desiredDefaultPolicyProofStateLocked(),
		Defaults:      make(map[string]string, len(m.profileDefaults)),
		Profiles:      make(map[string][]string, len(m.profileToRoles)),
		Priorities:    make(map[string]int, len(m.roles)),
	}
	for profile, owner := range m.profileDefaults {
		input.Defaults[profile] = owner
	}
	for profile, roles := range m.profileToRoles {
		input.Profiles[profile] = append([]string(nil), roles...)
		sort.Strings(input.Profiles[profile])
	}
	for name, role := range m.roles {
		if role != nil && role.cfg != nil {
			input.Priorities[name] = role.cfg.EffectiveEndpointPolicy().Priority
		}
	}
	m.mu.Unlock()
	encoded, err := json.Marshal(input)
	if err != nil {
		return [sha256.Size]byte{}, fmt.Errorf("encode Leshy policy fingerprint: %w", err)
	}
	return sha256.Sum256(encoded), nil
}

// ResumeManagedRoleRetirements performs the destructive metadata cleanup early
// in startup, but retains each resources_clean tombstone until Leshy has
// confirmed the final policy and desired/default state has been restored.
// retirementReloadMode says which Leshy restart a retirement permit covers.
type retirementReloadMode int

const (
	// retirementReloadInjected: a test hook stands in for the restart.
	retirementReloadInjected retirementReloadMode = iota
	// retirementReloadStartup: the queued start job of a core that is
	// still starting binds the permit through the authenticated peer.
	retirementReloadStartup
	// retirementReloadLive: a running core restarts Leshy itself.
	retirementReloadLive
)

func (m *Manager) FinalizeManagedRoleRetirements(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	m.policyMu.Lock()
	defer m.policyMu.Unlock()

	m.mu.Lock()
	stateDir := m.stateDir
	reloadHook := m.reloadHook
	m.mu.Unlock()
	if stateDir == "" {
		return nil
	}
	record, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		return err
	}
	if len(record.Retirements) == 0 {
		return nil
	}
	if len(record.Adds) != 0 {
		return fmt.Errorf("managed role retirement proof is blocked by an unfinished staged add")
	}
	for _, retirement := range record.Retirements {
		if retirement.Phase != managedRoleResourcesClean {
			return fmt.Errorf("role %q retirement is still in phase %q before startup proof", retirement.Role, retirement.Phase)
		}
	}

	mode := retirementReloadStartup
	if reloadHook != nil {
		mode = retirementReloadInjected
	}
	permit, err := m.prepareManagedRoleRetirementReloadPermit(ctx, mode)
	if err != nil {
		return fmt.Errorf("prepare the final managed-role Leshy proof: %w", err)
	}
	if reloadHook != nil {
		if err := reloadHook(ctx); err != nil {
			return fmt.Errorf("reload Leshy for managed-role retirement proof: %w", err)
		}
		if err := m.validateManagedRoleRetirementReloadPermit(ctx, permit); err != nil {
			return fmt.Errorf("verify the injected Leshy retirement proof: %w", err)
		}
	} else {
		defer m.revokeLeshyReloadPermit(permit.attemptID)
		service, err := m.readStartupLeshyServiceIdentity()
		if err != nil {
			return fmt.Errorf("read Leshy identity for managed-role retirement proof: %w", err)
		}
		jobID, jobType, jobActive, err := m.readStartupLeshyUnitJob()
		if err != nil {
			return fmt.Errorf("read the queued Leshy startup job for managed-role retirement proof: %w", err)
		}
		if service.ActiveState == "active" && jobID == "" && !jobActive {
			if err := m.verifyExistingLeshyStartupPolicyProof(ctx, permit, service); err != nil {
				return fmt.Errorf("the active Leshy invocation has no matching applied-policy proof: %w", err)
			}
		} else {
			if jobType != "start" || jobID == "" ||
				permit.expectedJobID == "" || jobID != permit.expectedJobID || !permit.bindInvocationOnPeer {
				return fmt.Errorf("managed-role retirement requires the exact queued Leshy start job; observed job type %q", jobType)
			}
			m.leshyStartupMu.Lock()
			if m.leshyReloadPermit != nil && time.Now().Before(m.leshyReloadPermit.expiresAt) {
				m.leshyStartupMu.Unlock()
				return fmt.Errorf("another Leshy startup permit is still active")
			}
			m.leshyReloadPermit = permit
			m.leshyStartupMu.Unlock()

			awaitCtx, cancel := context.WithTimeout(ctx, 55*time.Second)
			err = platformAwaitLeshyStartupRecovery(
				awaitCtx, permit, m.bindLeshyReloadPermit, m.startupLeshyObserver(), m.authorizeLeshyStartup,
			)
			cancel()
			if err != nil {
				return fmt.Errorf("await the exact queued Leshy startup job: %w", err)
			}
			if err := m.verifyLeshyReload(permit); err != nil {
				return fmt.Errorf("verify the Leshy invocation that consumed the retirement permit: %w", err)
			}
		}
		if err := m.validateManagedRoleRetirementReloadPermit(ctx, permit); err != nil {
			return fmt.Errorf("revalidate managed-role source policy after Leshy startup: %w", err)
		}
		if err := m.validateStartupLeshyExecutionAndFiles(permit); err != nil {
			return fmt.Errorf("verify the final Leshy execution and config identity: %w", err)
		}
	}

	m.mu.Lock()
	m.clearPolicyAuthorityDomainAfterProofLocked(policyAuthoritySourcePolicy)
	m.mu.Unlock()
	if err := m.publishDesiredDefaultPolicyProofLocked(ctx); err != nil {
		return fmt.Errorf("prove desired/default policy after Leshy retirement proof: %w", err)
	}

	current, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		return fmt.Errorf("re-read retirement identities before clearing startup proof fences: %w", err)
	}
	if len(current.Adds) != 0 || !sameManagedRoleRetirementRecords(current.Retirements, permit.retirementRecords) {
		return fmt.Errorf("managed role retirement identities changed after Leshy policy proof")
	}
	for _, retirement := range permit.retirementRecords {
		m.managedRoleRetirementStage("before_tombstone_clear")
		if err := removeManagedRoleLifecycleEntry(stateDir, retirement.Role, retirement.OperationID); err != nil {
			return fmt.Errorf("clear retirement %q after both startup proofs: %w", retirement.Role, err)
		}
		m.mu.Lock()
		m.clearPolicyAuthorityBlockerLocked(policyAuthorityManagedLifecycle, retirement.OperationID)
		m.mu.Unlock()
	}
	return nil
}

func (m *Manager) prepareManagedRoleRetirementReloadPermit(ctx context.Context, mode retirementReloadMode) (*leshyReloadPermit, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	startupGate := mode == retirementReloadStartup
	if startupGate {
		snapshot := m.Snapshot()
		if snapshot.StartupReady || !snapshot.ManagedMode || snapshot.RouteAuthorityReady {
			return nil, fmt.Errorf("a retirement startup permit requires managed startup with route authority fenced")
		}
	}
	m.mu.Lock()
	stateDir := m.stateDir
	configPath := m.leshyConfigPath
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	store := m.desiredStore
	m.mu.Unlock()
	if stateDir == "" || activationID == "" || modeGeneration == 0 || store == nil {
		return nil, fmt.Errorf("the managed-role retirement permit lacks managed state or durable desired state")
	}
	if configPath == "" {
		configPath = config.DefaultLeshyConfigPath()
	}
	committed, err := m.LoadCommittedManagedState()
	if err != nil || !committed.Managed || committed.Marker == nil ||
		committed.Marker.ActivationID != activationID || committed.Marker.ModeGeneration != modeGeneration {
		if err != nil {
			return nil, fmt.Errorf("read committed managed state for retirement proof: %w", err)
		}
		return nil, fmt.Errorf("the committed managed marker changed before retirement proof")
	}
	record, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		return nil, err
	}
	if len(record.Retirements) == 0 || len(record.Adds) != 0 {
		return nil, fmt.Errorf("the retirement permit does not cover a non-empty, add-free lifecycle record")
	}
	retirements := append([]managedRoleRetirement(nil), record.Retirements...)
	sort.Slice(retirements, func(i, j int) bool { return retirements[i].Role < retirements[j].Role })
	for _, retirement := range retirements {
		if retirement.Phase != managedRoleResourcesClean || retirement.ActivationID != activationID || retirement.Generation != modeGeneration {
			return nil, fmt.Errorf("retirement %q is not a resources_clean entry for the current activation", retirement.Role)
		}
		if slices.Contains(committed.Marker.ManagedZones, retirement.Zone) {
			return nil, fmt.Errorf("retired zone %q remains in the committed managed marker", retirement.Zone)
		}
		m.mu.Lock()
		_, stillLoaded := m.roles[retirement.Role]
		m.mu.Unlock()
		if stillLoaded {
			return nil, fmt.Errorf("retired role %q remains loaded before startup proof", retirement.Role)
		}
	}
	if err := m.proveDesiredDefaultPolicyLocked(ctx, "", false); err != nil {
		return nil, fmt.Errorf("validate restored desired/default policy before retirement permit: %w", err)
	}
	policy, err := m.captureLeshyRenderPolicyLocked(nil)
	if err != nil {
		return nil, err
	}
	rendered, zones, err := m.renderLeshyConfigWithZones(policy)
	if err != nil {
		return nil, fmt.Errorf("render strict final Leshy policy for retirement: %w", err)
	}
	if err := m.writeLeshyConfigPolicyLocked(policy); err != nil {
		return nil, fmt.Errorf("write strict final Leshy policy for retirement: %w", err)
	}
	for _, retirement := range retirements {
		for _, zone := range zones {
			if zone.Name == retirement.Zone {
				return nil, fmt.Errorf("retired zone %q remains in the rendered Leshy policy", retirement.Zone)
			}
		}
	}
	configBytes, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("read back final Leshy config for retirement proof: %w", err)
	}
	if !bytes.Equal(configBytes, rendered) {
		return nil, fmt.Errorf("the final Leshy config differs from the committed render inputs")
	}
	configSHA256 := sha256.Sum256(configBytes)
	policyFingerprint, err := m.leshyPolicyFingerprintLocked()
	if err != nil {
		return nil, err
	}
	durableDesired, err := store.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("read durable desired state for retirement permit: %w", err)
	}
	durableDesired = clonePersistedDesiredState(durableDesired)
	markerPath := m.managedMarkerPath()
	markerSHA256, err := fileSHA256(markerPath)
	if err != nil {
		return nil, fmt.Errorf("hash committed managed marker for retirement permit: %w", err)
	}
	currentIdentity := startupFileIdentity{SHA256: configSHA256}
	var service StartupLeshyServiceIdentity
	var binaryIdentity startupFileIdentity
	oldInvocationID, expectedJobID := "", ""
	bindInvocationOnPeer := false
	// A real restart, or a test that models the service through an observer,
	// is verified against the exact files and the exact service, whether the
	// core is starting or running.
	if mode != retirementReloadInjected || m.startupLeshyObserver() != nil {
		currentIdentity, err = m.readStartupFileIdentity(configPath)
		if err != nil || currentIdentity.SHA256 != configSHA256 {
			if err != nil {
				return nil, fmt.Errorf("identify generated Leshy config for retirement permit: %w", err)
			}
			return nil, fmt.Errorf("generated Leshy config identity changed after read-back")
		}
		service, err = m.readStartupLeshyServiceIdentity()
		if err != nil {
			return nil, fmt.Errorf("read Leshy service before retirement permit: %w", err)
		}
		if service.BinaryPath == "" || service.ConfigPath != configPath {
			return nil, fmt.Errorf("Leshy service identity does not match the final retirement config")
		}
		if err := validateStartupLeshyExecStart(service, nil); err != nil {
			return nil, err
		}
		binaryIdentity, err = m.readStartupFileIdentity(service.BinaryPath)
		if err != nil {
			return nil, fmt.Errorf("identify Leshy executable for retirement permit: %w", err)
		}
	}
	if mode == retirementReloadLive && service.InvocationID == "" {
		return nil, fmt.Errorf("running Leshy service has no invocation identity")
	}
	if mode != retirementReloadStartup {
		// The restart must create a new invocation of the running service.
		oldInvocationID = service.InvocationID
	}
	if startupGate {
		jobID, jobType, jobActive, jobErr := m.readStartupLeshyUnitJob()
		if jobErr != nil {
			return nil, fmt.Errorf("read queued Leshy job for retirement startup permit: %w", jobErr)
		}
		oldInvocationID, expectedJobID, bindInvocationOnPeer, err = startupRecoveryPermitIdentity(service, jobID, jobType, jobActive)
		if err != nil {
			return nil, fmt.Errorf("classify Leshy startup state for retirement permit: %w", err)
		}
	}
	attemptID, err := NewProfileSwitchID()
	if err != nil {
		return nil, err
	}
	permit := &leshyReloadPermit{
		kind:                 leshyReloadPermitManagedRoleRetirement,
		attemptID:            attemptID,
		stateDir:             stateDir,
		retirementRecords:    retirements,
		activationID:         activationID,
		modeGeneration:       modeGeneration,
		marker:               *committed.Marker,
		markerSHA256:         markerSHA256,
		configPath:           configPath,
		configSHA256:         configSHA256,
		configFileIdentity:   currentIdentity,
		binaryPath:           service.BinaryPath,
		binarySHA256:         binaryIdentity.SHA256,
		binaryFileIdentity:   binaryIdentity,
		execStartArgs:        append([]string(nil), service.ExecStartArgs...),
		oldInvocationID:      oldInvocationID,
		startupRecovery:      startupGate,
		bindInvocationOnPeer: bindInvocationOnPeer,
		expectedInvocationID: "",
		expectedJobID:        expectedJobID,
		policyFingerprint:    policyFingerprint,
		desired:              durableDesired,
		expiresAt:            time.Now().Add(leshyReloadPermitLifetime),
	}
	permit.marker = permitMarker(*committed.Marker)
	if err := m.validateManagedRoleRetirementReloadPermit(ctx, permit); err != nil {
		return nil, fmt.Errorf("validate managed-role retirement permit before publication: %w", err)
	}
	return permit, nil
}

func (m *Manager) validateManagedRoleRetirementReloadPermit(ctx context.Context, permit *leshyReloadPermit) error {
	if permit == nil || permit.kind != leshyReloadPermitManagedRoleRetirement || len(permit.retirementRecords) == 0 {
		return fmt.Errorf("the managed-role retirement permit is missing or malformed")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if permit.startupRecovery {
		snapshot := m.Snapshot()
		if snapshot.StartupReady || !snapshot.ManagedMode || snapshot.RouteAuthorityReady {
			return fmt.Errorf("managed startup or route-authority fencing changed during retirement proof")
		}
	}
	m.mu.Lock()
	stateDir := m.stateDir
	activationID := m.managedActivationID
	modeGeneration := m.modeGeneration
	store := m.desiredStore
	stillLoaded := make(map[string]bool, len(permit.retirementRecords))
	for _, retirement := range permit.retirementRecords {
		_, stillLoaded[retirement.Role] = m.roles[retirement.Role]
	}
	m.mu.Unlock()
	if stateDir != permit.stateDir || activationID != permit.activationID || modeGeneration != permit.modeGeneration || store == nil {
		return fmt.Errorf("managed activation changed during retirement proof")
	}
	for role, loaded := range stillLoaded {
		if loaded {
			return fmt.Errorf("retired role %q was restored during startup proof", role)
		}
	}
	committed, err := m.LoadCommittedManagedState()
	if err != nil || !committed.Managed || committed.Marker == nil || !sameManagedMarker(*committed.Marker, permit.marker) {
		if err != nil {
			return fmt.Errorf("reread committed managed marker during retirement proof: %w", err)
		}
		return fmt.Errorf("committed managed marker changed during retirement proof")
	}
	markerSHA256, err := fileSHA256(m.managedMarkerPath())
	if err != nil || markerSHA256 != permit.markerSHA256 {
		if err != nil {
			return fmt.Errorf("rehash managed marker during retirement proof: %w", err)
		}
		return fmt.Errorf("managed marker bytes changed during retirement proof")
	}
	record, err := readManagedRoleLifecycle(stateDir)
	if err != nil {
		return err
	}
	if len(record.Adds) != 0 || !sameManagedRoleRetirementRecords(record.Retirements, permit.retirementRecords) {
		return fmt.Errorf("durable retirement identities changed during startup proof")
	}
	for _, retirement := range permit.retirementRecords {
		if retirement.Phase != managedRoleResourcesClean || retirement.ActivationID != activationID || retirement.Generation != modeGeneration {
			return fmt.Errorf("retirement %q is no longer resources_clean for the committed activation", retirement.Role)
		}
		if slices.Contains(committed.Marker.ManagedZones, retirement.Zone) {
			return fmt.Errorf("retired zone %q returned to the managed marker", retirement.Zone)
		}
	}
	if err := m.proveDesiredDefaultPolicyLocked(ctx, "", false); err != nil {
		return fmt.Errorf("desired/default inputs changed during retirement proof: %w", err)
	}
	policyFingerprint, err := m.leshyPolicyFingerprintLocked()
	if err != nil {
		return err
	}
	if policyFingerprint != permit.policyFingerprint {
		return fmt.Errorf("final Leshy policy fingerprint changed during retirement proof")
	}
	policy, err := m.captureLeshyRenderPolicyLocked(nil)
	if err != nil {
		return err
	}
	rendered, zones, err := m.renderLeshyConfigWithZones(policy)
	if err != nil {
		return fmt.Errorf("re-render Leshy policy during retirement proof: %w", err)
	}
	for _, retirement := range permit.retirementRecords {
		for _, zone := range zones {
			if zone.Name == retirement.Zone {
				return fmt.Errorf("retired zone %q returned to the rendered Leshy policy", retirement.Zone)
			}
		}
	}
	configBytes, err := os.ReadFile(permit.configPath)
	if err != nil {
		return fmt.Errorf("read final Leshy config during retirement proof: %w", err)
	}
	if !bytes.Equal(configBytes, rendered) || sha256.Sum256(configBytes) != permit.configSHA256 {
		return fmt.Errorf("final Leshy config digest no longer matches the retirement permit")
	}
	durableDesired, err := store.Load(ctx)
	if err != nil || !persistedDesiredStatesEqual(durableDesired, permit.desired) {
		if err != nil {
			return fmt.Errorf("reread durable desired state during retirement proof: %w", err)
		}
		return fmt.Errorf("durable desired state changed during retirement proof")
	}
	return nil
}

func (m *Manager) verifyExistingLeshyStartupPolicyProof(
	ctx context.Context,
	permit *leshyReloadPermit,
	service StartupLeshyServiceIdentity,
) error {
	m.leshyStartupMu.Lock()
	receipt := m.verifiedLeshyStartupPolicyProof
	if receipt != nil {
		copy := *receipt
		receipt = &copy
	}
	m.leshyStartupMu.Unlock()
	if receipt == nil || service.ActiveState != "active" || service.MainPID <= 0 ||
		service.InvocationID != receipt.InvocationID || receipt.ConfigSHA256 != permit.configSHA256 ||
		receipt.PolicyFingerprint != permit.policyFingerprint {
		return fmt.Errorf("no verified startup receipt matches the active invocation, final policy and config digest")
	}
	jobID, _, jobActive, err := m.readStartupLeshyUnitJob()
	if err != nil || jobID != "" || jobActive {
		if err != nil {
			return fmt.Errorf("reread Leshy unit job for active policy receipt: %w", err)
		}
		return fmt.Errorf("a Leshy systemd job appeared while reusing an active policy receipt: id_present=%t active=%t", jobID != "", jobActive)
	}
	if service.BinaryPath != permit.binaryPath || service.ConfigPath != permit.configPath {
		return fmt.Errorf("active Leshy service paths differ from the retirement permit")
	}
	if err := validateStartupLeshyExecStart(service, permit.execStartArgs); err != nil {
		return err
	}
	if err := m.validateStartupLeshyExecutionAndFiles(permit); err != nil {
		return err
	}
	process, err := m.readStartupLeshyProcessIdentity(service.MainPID)
	if err != nil {
		return err
	}
	if !sameStartupProcessIdentity(receipt.Process, process) {
		return fmt.Errorf("the active Leshy process differs from the verified startup receipt")
	}
	serviceAfter, err := m.readStartupLeshyServiceIdentity()
	if err != nil || !sameStartupLeshyServiceIdentity(service, serviceAfter) {
		return fmt.Errorf("active Leshy invocation changed while reusing its policy receipt")
	}
	processAfter, err := m.readStartupLeshyProcessIdentity(service.MainPID)
	if err != nil || !sameStartupProcessIdentity(process, processAfter) {
		return fmt.Errorf("active Leshy process changed while reusing its policy receipt")
	}
	return m.validateManagedRoleRetirementReloadPermit(ctx, permit)
}

func sameManagedRoleRetirementRecords(left, right []managedRoleRetirement) bool {
	left = append([]managedRoleRetirement(nil), left...)
	right = append([]managedRoleRetirement(nil), right...)
	sort.Slice(left, func(i, j int) bool { return left[i].Role < left[j].Role })
	sort.Slice(right, func(i, j int) bool { return right[i].Role < right[j].Role })
	return slices.Equal(left, right)
}
