package control

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sync"

	"github.com/smollgreymouse/kikimora/toad/internal/config"
	"github.com/smollgreymouse/kikimora/toad/internal/core"
	"github.com/smollgreymouse/kikimora/toad/internal/endpoint"
	"github.com/smollgreymouse/kikimora/toad/internal/leshy"
	"github.com/smollgreymouse/kikimora/toad/internal/netstate"
	"github.com/smollgreymouse/kikimora/toad/internal/parking"
	"github.com/smollgreymouse/kikimora/toad/internal/platform"
	"github.com/smollgreymouse/kikimora/toad/internal/routing"
	"github.com/smollgreymouse/kikimora/toad/internal/toadctl"
)

// RecoveryServices are the concrete resource owners used by the ordered core
// recovery transaction. Each writer is injected so tests can use a fake kernel
// while production supplies the Linux netlink and Leshy adapters.
type RecoveryServices struct {
	Routes   platform.RouteManager
	Executor routing.Executor
	Resolver endpoint.Resolver
	Leshy    leshy.Bridge
}

type recoveryDriver struct {
	manager         *Manager
	services        RecoveryServices
	mu              sync.Mutex
	endpoints       map[string]*endpoint.Manager
	parking         *parking.Manager
	ownership       *routing.MemoryOwnership
	ownershipLoaded map[string]bool
	baselines       map[string][]parking.OwnedRoute
	// frozenSelected holds the stable ownership set FreezeSelected captured
	// for the managed recovery transaction (08D §8).
	frozenSelected map[string][]routing.SelectedRoute
}

// NewRecoveryDriver wires the resource owners to the manager. It does not
// enable automatic recovery; callers must explicitly set the global gate.
func NewRecoveryDriver(manager *Manager, services RecoveryServices) core.RecoveryDriver {
	return &recoveryDriver{
		manager:         manager,
		services:        services,
		endpoints:       make(map[string]*endpoint.Manager),
		ownership:       routing.NewMemoryOwnership(),
		ownershipLoaded: make(map[string]bool),
		baselines:       make(map[string][]parking.OwnedRoute),
	}
}

func (d *recoveryDriver) role(name string) (*role, core.RoleRuntime, error) {
	d.manager.mu.Lock()
	defer d.manager.mu.Unlock()
	r, ok := d.manager.roles[name]
	if !ok {
		return nil, core.RoleRuntime{}, fmt.Errorf("unknown Toad %q", name)
	}
	product, _ := d.manager.product.Role(name)
	copy := *r
	return &copy, product, nil
}

func (d *recoveryDriver) ObserveRoutes(ctx context.Context, role string) error {
	if d.managedSelected(role) {
		// PC8B §2.4: a pending default-route handover resumes before any
		// ordinary recovery step may mutate this role's resources.
		if err := d.manager.resumeBypassHandover(ctx, role); err != nil {
			return err
		}
		// Managed ownership is explicit (registry + checkpoint): there is no
		// baseline/delta discovery to observe or restore.
		return nil
	}
	if d.services.Executor == nil {
		return nil
	}
	if _, err := d.services.Executor.Snapshot(ctx); err != nil {
		return err
	}
	return d.restoreOwnershipCheckpoint(ctx, role)
}

func (d *recoveryDriver) Park(ctx context.Context, role string) error {
	if d.managedSelected(role) {
		// The recovery engine freezes the role (FreezeSelected) before its
		// Park step. ShutdownProduct's direct safety sequence reaches Park
		// without that step, and the park transaction requires a frozen role
		// — without the freeze the transient-restart teardown (AUD4 D16b)
		// silently skipped the parks and the withdrawal for every managed
		// role with live selected ownership.
		if err := d.FreezeSelected(ctx, role); err != nil {
			return err
		}
		return d.parkRegistered(ctx, role)
	}
	if d.services.Executor == nil {
		return nil
	}
	if err := d.restoreOwnershipCheckpoint(ctx, role); err != nil {
		return err
	}
	manager := d.parkingManager()
	// A checkpoint restored after a core crash may already prove that fail-closed
	// parks are present in the kernel. Do not replace that state with an empty
	// ownership set merely because the replacement Toad has a new ifindex.
	if existing := manager.Snapshot(role); existing.Active {
		product, _ := d.manager.product.Role(role)
		_ = d.manager.product.UpdateRoleResources(role, product.Endpoint, product.Publication, existing, product.Validation)
		return d.writeOwnershipCheckpoint(role)
	}
	if err := manager.PrepareOwnedWithdrawal(ctx, role, d.ownership.Snapshot(role)); err != nil {
		return err
	}
	product, _ := d.manager.product.Role(role)
	_ = d.manager.product.UpdateRoleResources(role, product.Endpoint, product.Publication, manager.Snapshot(role), product.Validation)
	return d.writeOwnershipCheckpoint(role)
}

func (d *recoveryDriver) Withdraw(ctx context.Context, role string) error {
	if d.services.Leshy == nil {
		return nil
	}
	r, _, err := d.role(role)
	if err != nil {
		return err
	}
	zone := r.cfg.EffectiveEndpointPolicy().Zone
	if zone == "" {
		return fmt.Errorf("role %q has no Leshy zone", role)
	}
	if err := d.services.Leshy.Withdraw(ctx, zone); err != nil {
		return err
	}
	product, _ := d.manager.product.Role(role)
	if d.managedSelected(role) {
		// AUD3 (2026-11-16 post-e7ec9c2 audit §4.3): recovery already owns
		// FreezeSelected -> ... -> UnfreezeSelected, so Withdraw must not
		// invent a second generation increment. Preserving the zone and the
		// current generation makes the later UnfreezeSelected bump visible to
		// pinned Leshy as zone + changed generation, which is exactly the
		// invalidation it requires on a managed withdrawal.
		_ = d.manager.product.UpdateRoleResources(role, product.Endpoint, leshy.PublicationState{
			Published:  false,
			Zone:       zone,
			Generation: d.manager.selectedRoutes.currentGeneration(role),
			Families:   product.Validation.Families,
		}, product.Parking, product.Validation)
		return nil
	}
	_ = d.manager.product.UpdateRoleResources(role, product.Endpoint, leshy.PublicationState{}, product.Parking, product.Validation)
	return nil
}

func (d *recoveryDriver) Quiesce(ctx context.Context, role string) error {
	return d.callToad(ctx, role, toadctl.Request{Version: toadctl.ProtocolVersion, Method: "Quiesce"})
}

// ReleaseResources removes every resource the driver owns for the role as part
// of an explicit disconnect: the Leshy publication, the endpoint policy
// (rules, host routes and the table-51890 sentinels when this role is the last
// owner), the fail-closed parks and the ownership checkpoint. An incomplete
// release returns an error naming the leftovers observed before the attempt;
// the caller must never report a clean disconnect from it.
func (d *recoveryDriver) ReleaseResources(ctx context.Context, role string) error {
	r, product, err := d.role(role)
	if err != nil {
		return err
	}
	if d.managedSelected(role) {
		// Managed disconnect: retire the explicitly registered routes
		// through the same single writer and clear the parks. The legacy
		// baseline/delta machinery is never consulted (08D §9).
		if errs := d.releaseManagedSelected(ctx, role); len(errs) > 0 {
			return fmt.Errorf("managed release for %q: %w", role, errors.Join(errs...))
		}
		return nil
	}
	// Crash-inherited parks live in the kernel and in the on-disk checkpoint,
	// not in this process's in-memory manager: without restoring the
	// checkpoint first, Clear is a silent no-op and a crashed core's parks
	// would survive the disconnect as a false success. Inventory is captured
	// after the restore but before any mutation: after Clear the in-memory
	// park state is gone regardless of whether the kernel ops succeeded, so
	// post-hoc values would always read clean.
	if err := d.restoreOwnershipCheckpoint(ctx, role); err != nil {
		return fmt.Errorf("load ownership checkpoint for %q: %w", role, err)
	}
	parksBefore := d.parkingManager().Snapshot(role)
	ownedBefore := len(d.ownership.Snapshot(role))
	var errs []error
	if r.cfg != nil {
		policy := r.cfg.EffectiveEndpointPolicy()
		if policy.Zone != "" && d.services.Leshy != nil {
			if err := d.services.Leshy.Withdraw(ctx, policy.Zone); err != nil {
				errs = append(errs, fmt.Errorf("withdraw publication for %q: %w", role, err))
			} else {
				_ = d.manager.product.UpdateRoleResources(role, product.Endpoint, leshy.PublicationState{}, product.Parking, product.Validation)
			}
		}
		// A policy without a zone was never applied (ApplyEndpoint requires
		// one), so there is nothing in the kernel to remove; calling
		// RemoveEndpointPolicy with an invalid policy would just fail.
		if policy.Valid() && d.services.Routes != nil {
			if err := d.services.Routes.RemoveEndpointPolicy(ctx, policy); err != nil {
				errs = append(errs, fmt.Errorf("remove endpoint policy for %q: %w", role, err))
			}
		}
	}
	if err := d.parkingManager().Clear(ctx, role); err != nil {
		errs = append(errs, fmt.Errorf("release parks for %q: %w", role, err))
	}
	// A surviving checkpoint would resurrect stale ownership on the next
	// start; clear the in-memory view and rewrite the empty checkpoint.
	d.ownership.Remove(role)
	d.mu.Lock()
	d.baselines[role] = nil
	d.mu.Unlock()
	if err := d.writeOwnershipCheckpoint(role); err != nil {
		errs = append(errs, fmt.Errorf("clear ownership checkpoint for %q: %w", role, err))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%w (before release: parks-active=%v parked-prefixes=%d owned-routes=%d publication=%v)",
			err, parksBefore.Active, len(parksBefore.Prefixes), ownedBefore, product.Publication.Published)
	}
	return nil
}

func (d *recoveryDriver) Rebind(ctx context.Context, role string) error {
	underlay := d.manager.currentUnderlay()
	binding := bindingFromUnderlay(underlay)
	return d.callToad(ctx, role, toadctl.Request{Version: toadctl.ProtocolVersion, Method: "Rebind", Binding: &binding})
}

// resumeBypassHandover is the PC8B §2.4 recovery entry: a source role with
// pending default-route handover evidence resumes the protected A->B handover
// toward the current strict bypass owner. Cases:
//
//	target == direct:   retire source bypass selected/park evidence safely
//	target == source:   restore/reconcile source rows under existing parks,
//	                    prove the exact winner, retire the parks
//	target == another:  apply the captured prefixes to the target while the
//	                    source parks stay Active, prove the target identities,
//	                    retire the source parks and bypass records
//
// Retryable target-not-ready failures keep the parks, the fence and the
// policy quarantine; the existing recovery backoff retries after the target
// role converges.
func (m *Manager) resumeBypassHandover(ctx context.Context, sourceRole string) error {
	m.mu.Lock()
	target := m.bypassMode
	_, pending := m.bypassRecoveryOwners[sourceRole]
	m.mu.Unlock()
	if !pending {
		return nil
	}
	if target == "" || target == config.BypassDirect {
		// direct: the catch-all ownership is explicitly retired.
		if err := m.selectedRoutes.FlushBypassOwner(ctx, sourceRole); err != nil {
			return fmt.Errorf("retire the source bypass evidence for %q: %w", sourceRole, err)
		}
		m.finishBypassHandover(sourceRole)
		return nil
	}
	if target == sourceRole {
		// Same owner survived the crash: restore the exact rows under the
		// existing parks, prove them, retire the parks.
		product, _ := m.product.Role(sourceRole)
		if err := m.selectedRoutes.Restore(ctx, sourceRole,
			product.Validation.Families.IPv4.Ready,
			product.Validation.Families.IPv6.Ready); err != nil {
			return fmt.Errorf("restore the bypass rows for %q: %w", sourceRole, err)
		}
		if err := m.selectedRoutes.ObserveRestoration(ctx, sourceRole); err != nil {
			return fmt.Errorf("prove the restored bypass rows for %q: %w", sourceRole, err)
		}
		generation := m.selectedRoutes.Unfreeze(sourceRole)
		m.publishSnapshotGeneration(sourceRole, generation)
		m.finishBypassHandover(sourceRole)
		return nil
	}
	// Another role owns the default route now: transfer while the source
	// parks stay Active.
	m.mu.Lock()
	targetRole, ok := m.roles[target]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("the committed bypass owner %q is not loaded", target)
	}
	if !targetRole.enabled {
		return fmt.Errorf("the committed bypass owner %q is not desired yet", target)
	}
	product, _ := m.product.Role(target)
	if !product.Validation.Healthy {
		return fmt.Errorf("the committed bypass owner %q is not healthy yet: %s", target, product.Validation.Reason)
	}
	intents, err := m.selectedRoutes.SnapshotBypassIntents(sourceRole)
	if err != nil {
		return fmt.Errorf("snapshot the source bypass intents for %q: %w", sourceRole, err)
	}
	if err := m.selectedRoutes.ApplyBypassToOwner(ctx, target, intents); err != nil {
		return fmt.Errorf("apply the bypass intents to %q: %w", target, err)
	}
	if err := m.selectedRoutes.CommitBypassHandover(ctx, sourceRole, intents); err != nil {
		return fmt.Errorf("retire the source parks and records for %q: %w", sourceRole, err)
	}
	m.finishBypassHandover(sourceRole)
	return nil
}

// finishBypassHandover removes one source from the pending set; the last one
// clears the fence, the quarantine and bumps the snapshot (PC8B §2.4).
func (m *Manager) finishBypassHandover(sourceRole string) {
	m.mu.Lock()
	delete(m.bypassRecoveryOwners, sourceRole)
	if len(m.bypassRecoveryOwners) == 0 {
		m.bypassTransition = bypassTransition{}
		m.clearPolicyAuthorityAfterProofLocked()
	}
	m.bumpLocked()
	m.mu.Unlock()
}

// publishSnapshotGeneration refreshes the product publication generation
// after an Unfreeze (shared by the handover paths).
func (m *Manager) publishSnapshotGeneration(role string, generation uint64) {
	product, _ := m.product.Role(role)
	_ = m.product.UpdateRoleResources(role, product.Endpoint, leshy.PublicationState{
		Published:  product.Publication.Published,
		Zone:       product.Publication.Zone,
		Interface:  product.Publication.Interface,
		Generation: generation,
		Families:   product.Validation.Families,
	}, product.Parking, product.Validation)
}

func (d *recoveryDriver) ApplyEndpoint(ctx context.Context, role string) error {
	if d.services.Routes == nil {
		return nil
	}
	r, product, err := d.role(role)
	if err != nil {
		return err
	}
	if r.cfg == nil {
		return fmt.Errorf("role %q has no config", role)
	}
	underlay := d.manager.currentUnderlay()
	policy := r.cfg.EffectiveEndpointPolicy()
	if policy.Zone == "" || policy.Priority == 0 {
		return fmt.Errorf("role %q has no endpoint policy zone/priority", role)
	}
	endpointManager := d.endpointManager(role)
	configured, err := r.cfg.ResolveTransportEndpoints(ctx)
	if err != nil {
		return fmt.Errorf("resolve endpoint policy for %q: %w", role, err)
	}
	state, refreshErr := endpointManager.RefreshSpecsWithError(ctx, underlay.Epoch, configured, d.services.Resolver)
	if errors.Is(refreshErr, endpoint.ErrResolutionUnavailable) {
		return fmt.Errorf("%w: endpoint policy for %q: %v", core.ErrEndpointResolutionPending, role, refreshErr)
	}
	if refreshErr != nil {
		return fmt.Errorf("refresh endpoint policy for %q: %w", role, refreshErr)
	}
	if state.State != "ready" {
		return fmt.Errorf("endpoint policy for %q is %s: %s", role, state.State, state.LastError)
	}
	for _, address := range state.Resolved {
		prefix := netip.PrefixFrom(address.Addr(), address.Addr().BitLen())
		path := underlay.IPv4
		if address.Addr().Is6() {
			path = underlay.IPv6
		}
		if path == nil || path.IfIndex <= 0 {
			return fmt.Errorf("%w: no physical path for endpoint %s", core.ErrUnderlayPathUnavailable, address)
		}
		policy.Routes = append(policy.Routes, endpoint.Route{Prefix: prefix, Gateway: path.Gateway, IfIndex: path.IfIndex, Metric: 1})
	}
	if err := d.services.Routes.ReconcileEndpointPolicy(ctx, policy); err != nil {
		return err
	}
	_ = d.manager.product.UpdateRoleResources(role, state, product.Publication, product.Parking, product.Validation)
	return nil
}

// ReloadConfig replaces the Toad process so it reads the edited configuration
// from disk (09G-W5.6). It never calls ConnectRole: desired=true is already
// committed, and re-running the connect path would duplicate policy work.
func (d *recoveryDriver) ReloadConfig(ctx context.Context, role string) error {
	return d.manager.replaceRoleProcessForConfigReload(ctx, role)
}

func (d *recoveryDriver) StartTransport(ctx context.Context, role string) error {
	r, _, err := d.role(role)
	if err != nil {
		return err
	}
	underlay := d.manager.currentUnderlay()
	binding := bindingFromUnderlay(underlay)
	response, callErr := d.callToadResponse(ctx, role, toadctl.Request{Version: toadctl.ProtocolVersion, Method: "RestartTransport", Binding: &binding})
	if callErr == nil && response.OK {
		return nil
	}
	if response.Error != nil && response.Error.Code != "capability_unsupported" {
		return response.Error
	}
	// Protocols without stable-TUN restart use a full process replacement.
	// Process launch is asynchronous: the replacement control socket and
	// RouteReady snapshot are not authoritative yet. Stop this recovery
	// transaction here and let the new generation's normal validation/activation
	// path resume endpoint publication and parking restoration.
	if err := d.manager.restartRole(ctx, role, r); err != nil {
		return err
	}
	return core.ErrToadRestartPending
}

func (d *recoveryDriver) Validate(ctx context.Context, role string) error {
	return d.manager.ValidateRole(ctx, role)
}

func (d *recoveryDriver) Publish(ctx context.Context, role string) error {
	if d.services.Leshy == nil {
		return nil
	}
	r, _, err := d.role(role)
	if err != nil {
		return err
	}
	if r.observed.Interface.Name == "" || r.observed.Interface.IfIndex <= 0 {
		return fmt.Errorf("role %q has no validated interface", role)
	}
	if !d.managedSelected(role) {
		if err := d.captureOwnershipBaseline(ctx, role, r); err != nil {
			return err
		}
	}
	publication := leshy.RolePublication{Role: role, Zone: r.cfg.EffectiveEndpointPolicy().Zone, Interface: r.observed.Interface.Name}
	if err := d.services.Leshy.Publish(ctx, publication); err != nil {
		return err
	}
	product, _ := d.manager.product.Role(role)
	publicationState := leshy.PublicationState{Published: true, Zone: publication.Zone, Interface: publication.Interface, Families: product.Validation.Families}
	if d.managedSelected(role) {
		// AUD3 (2026-11-16 post-e7ec9c2 audit §4.3): open the selected
		// admission only after the publication file succeeded — a small
		// fail-closed window (Ensure denied while frozen) is preferred over
		// accepting routes for a publication that failed to appear. The
		// opening keeps the invalidation generation, so a republish after a
		// departure never re-uses a generation Leshy has not seen change.
		publicationState.Generation = d.manager.selectedRoutes.OpenPublication(role)
	}
	_ = d.manager.product.UpdateRoleResources(role, product.Endpoint, publicationState, product.Parking, product.Validation)
	return nil
}

func (d *recoveryDriver) ResyncLeshy(ctx context.Context, role string) error {
	if d.services.Leshy == nil {
		return nil
	}
	r, _, err := d.role(role)
	if err != nil {
		return err
	}
	zone := r.cfg.EffectiveEndpointPolicy().Zone
	if zone == "" {
		return fmt.Errorf("role %q has no Leshy zone", role)
	}
	if err := d.services.Leshy.Resync(ctx, zone); err != nil {
		return err
	}
	return d.captureOwnedDelta(ctx, role, r)
}

func (d *recoveryDriver) ObserveRestoration(ctx context.Context, role string) error {
	if d.managedSelected(role) {
		return d.observeRegisteredRestoration(ctx, role)
	}
	if d.services.Executor == nil {
		return nil
	}
	if r, _, err := d.role(role); err == nil {
		if err := d.captureOwnedDelta(ctx, role, r); err != nil {
			return err
		}
	}
	manager := d.parkingManager()
	if _, err := manager.ObserveRestorationFromKernel(ctx, role); err != nil {
		return err
	}
	state := manager.Snapshot(role)
	product, _ := d.manager.product.Role(role)
	_ = d.manager.product.UpdateRoleResources(role, product.Endpoint, product.Publication, state, product.Validation)
	if err := d.writeOwnershipCheckpoint(role); err != nil {
		return err
	}
	if state.Active {
		return parking.ErrRoutesStillParked
	}
	return nil
}

func (d *recoveryDriver) ownershipCheckpointPath(role string) (string, error) {
	r, _, err := d.role(role)
	if err != nil {
		return "", err
	}
	if r.cfg == nil || r.cfg.StateDir == "" {
		return "", fmt.Errorf("role %q has no state directory", role)
	}
	return filepath.Join(r.cfg.StateDir, "parking.json"), nil
}

func (d *recoveryDriver) restoreOwnershipCheckpoint(ctx context.Context, role string) error {
	d.mu.Lock()
	if d.ownershipLoaded[role] {
		d.mu.Unlock()
		return nil
	}
	d.mu.Unlock()

	path, err := d.ownershipCheckpointPath(role)
	if err != nil {
		return err
	}
	checkpoint, err := parking.ReadCheckpoint(path)
	if os.IsNotExist(err) {
		d.mu.Lock()
		d.ownershipLoaded[role] = true
		d.mu.Unlock()
		return nil
	}
	if err != nil {
		// An undecodable checkpoint (torn write, disk corruption) used to
		// block every Park/ReleaseResources for the role for ever. The kernel
		// verification in parking.RestoreCheckpoint makes stale data harmless:
		// treat the file as absent and let the daemon rename it out of the way.
		d.mu.Lock()
		d.ownershipLoaded[role] = true
		d.mu.Unlock()
		_ = os.Rename(path, path+".corrupt")
		Debugf("parking checkpoint %s is undecodable, quarantined: %v", path, err)
		return nil
	}
	r, _, err := d.role(role)
	if err != nil {
		return err
	}
	if checkpoint.Role != role {
		return fmt.Errorf("parking checkpoint role mismatch: got %q want %q", checkpoint.Role, role)
	}
	manager := d.parkingManager()
	if err := manager.RestoreCheckpoint(ctx, checkpoint); err != nil {
		return err
	}
	identityMatches := checkpoint.Role == role &&
		checkpoint.Interface == r.observed.Interface.Name &&
		checkpoint.IfIndex == r.observed.Interface.IfIndex
	if !identityMatches {
		// Ownership/baseline evidence is tied to one concrete route-target
		// identity and must not cross an ifindex change. Verified fail-closed
		// parks are different: they are kernel state keyed by destination prefix
		// and must survive a core crash until a real route is restored.
		d.ownership.Remove(role)
		d.mu.Lock()
		d.baselines[role] = nil
		d.ownershipLoaded[role] = true
		d.mu.Unlock()
		return d.writeOwnershipCheckpoint(role)
	}
	owned := make([]routing.SelectedRouteOwner, 0, len(checkpoint.Observed))
	for _, value := range checkpoint.Observed {
		if value.Role == role && value.IfIndex == checkpoint.IfIndex && routing.IsHostPrefix(value.Prefix) {
			owned = append(owned, routing.SelectedRouteOwner{
				Role: role, Interface: value.Interface, IfIndex: value.IfIndex, Prefix: value.Prefix,
			})
		}
	}
	d.ownership.Replace(role, owned)
	d.mu.Lock()
	d.baselines[role] = append([]parking.OwnedRoute(nil), checkpoint.Baseline...)
	d.ownershipLoaded[role] = true
	d.mu.Unlock()
	return nil
}

func (d *recoveryDriver) captureOwnershipBaseline(ctx context.Context, role string, r *role) error {
	if d.services.Executor == nil {
		return nil
	}
	kernel, err := d.services.Executor.Snapshot(ctx)
	if err != nil {
		return err
	}
	baseline := selectedRouteCandidates(kernel, role, r.observed.Interface.Name, r.observed.Interface.IfIndex)
	d.mu.Lock()
	d.baselines[role] = baseline
	d.ownershipLoaded[role] = true
	d.mu.Unlock()
	return d.writeOwnershipCheckpoint(role)
}

func (d *recoveryDriver) captureOwnedDelta(ctx context.Context, role string, r *role) error {
	if d.services.Executor == nil {
		return nil
	}
	kernel, err := d.services.Executor.Snapshot(ctx)
	if err != nil {
		return err
	}
	current := selectedRouteCandidates(kernel, role, r.observed.Interface.Name, r.observed.Interface.IfIndex)
	d.mu.Lock()
	baseline := append([]parking.OwnedRoute(nil), d.baselines[role]...)
	d.mu.Unlock()
	if baseline == nil {
		return nil
	}
	baselineSet := make(map[netip.Prefix]bool, len(baseline))
	for _, value := range baseline {
		baselineSet[value.Prefix] = true
	}
	owned := make([]routing.SelectedRouteOwner, 0, len(current))
	for _, value := range current {
		if parking.IsCandidate(value, baselineSet) {
			owned = append(owned, routing.SelectedRouteOwner{
				Role: role, Interface: value.Interface, IfIndex: value.IfIndex, Prefix: value.Prefix,
			})
		}
	}
	if len(owned) != 0 || len(d.ownership.Snapshot(role)) == 0 {
		d.ownership.Replace(role, owned)
	}
	return d.writeOwnershipCheckpoint(role)
}

func selectedRouteCandidates(kernel routing.KernelState, role, iface string, ifindex int) []parking.OwnedRoute {
	if role == "" || iface == "" || ifindex <= 0 {
		return nil
	}
	seen := make(map[netip.Prefix]bool)
	out := make([]parking.OwnedRoute, 0)
	for _, route := range kernel.Routes {
		if route.Kind != "route" || route.Table == 51890 || route.IfIndex != ifindex || route.Protocol != 4 {
			continue
		}
		prefix, err := netip.ParsePrefix(route.Prefix)
		if err != nil || !routing.IsHostPrefix(prefix) || seen[prefix] {
			continue
		}
		seen[prefix] = true
		out = append(out, parking.OwnedRoute{Role: role, Interface: iface, IfIndex: ifindex, Prefix: prefix})
	}
	return out
}

func (d *recoveryDriver) writeOwnershipCheckpoint(role string) error {
	path, err := d.ownershipCheckpointPath(role)
	if err != nil {
		return err
	}
	r, _, err := d.role(role)
	if err != nil {
		return err
	}
	d.mu.Lock()
	baseline := append([]parking.OwnedRoute(nil), d.baselines[role]...)
	d.mu.Unlock()
	selected := d.ownership.Snapshot(role)
	observed := make([]parking.OwnedRoute, 0, len(selected))
	for _, value := range selected {
		observed = append(observed, parking.OwnedRoute{
			Role: value.Role, Interface: value.Interface, IfIndex: value.IfIndex, Prefix: value.Prefix,
		})
	}
	state := d.parkingManager().Snapshot(role)
	parked := make([]parking.OwnedRoute, 0, len(state.Prefixes))
	for _, prefix := range state.Prefixes {
		parked = append(parked, parking.OwnedRoute{
			Role: role, Interface: r.observed.Interface.Name, IfIndex: r.observed.Interface.IfIndex, Prefix: prefix,
		})
	}
	return parking.WriteCheckpoint(path, parking.Checkpoint{
		Role: role, Interface: r.observed.Interface.Name, IfIndex: r.observed.Interface.IfIndex,
		Baseline: baseline, Observed: observed, Parked: parked,
	})
}

func (d *recoveryDriver) parkingManager() *parking.Manager {
	// Keep one parking manager per recovery driver without expanding Manager's
	// public state. The executor is serialized by the caller's service wiring.
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.parking == nil {
		d.parking = parking.NewManager(d.services.Executor)
	}
	return d.parking
}

func (d *recoveryDriver) endpointManager(role string) *endpoint.Manager {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.endpoints[role] == nil {
		d.endpoints[role] = &endpoint.Manager{}
	}
	return d.endpoints[role]
}

func (d *recoveryDriver) callToad(ctx context.Context, role string, request toadctl.Request) error {
	response, err := d.callToadResponse(ctx, role, request)
	if err != nil {
		return err
	}
	if !response.OK {
		if response.Error != nil {
			return response.Error
		}
		return fmt.Errorf("Toad %q rejected %s", role, request.Method)
	}
	return nil
}

func (d *recoveryDriver) callToadResponse(ctx context.Context, role string, request toadctl.Request) (toadctl.Response, error) {
	d.manager.mu.Lock()
	r, ok := d.manager.roles[role]
	socket := ""
	if ok {
		socket = r.controlSocket
	}
	d.manager.mu.Unlock()
	if !ok {
		return toadctl.Response{}, fmt.Errorf("unknown Toad %q", role)
	}
	if socket == "" {
		return toadctl.Response{}, fmt.Errorf("Toad %q has no live control socket", role)
	}
	if request.Generation == 0 {
		switch request.Method {
		case "Quiesce", "Validate", "Rebind", "RestartTransport", "Stop":
			if productRole, exists := d.manager.product.Role(role); exists {
				request.Generation = productRole.ToadGeneration
			}
		}
	}
	return (toadctl.Client{Socket: socket}).Call(ctx, request)
}

func bindingFromUnderlay(snapshot netstate.Snapshot) toadctl.UnderlayBinding {
	var result toadctl.UnderlayBinding
	if snapshot.IPv4 != nil {
		result.IPv4 = &toadctl.PathBinding{IfIndex: snapshot.IPv4.IfIndex, Interface: snapshot.IPv4.Interface, Source: snapshot.IPv4.PreferredSrc}
	}
	if snapshot.IPv6 != nil {
		result.IPv6 = &toadctl.PathBinding{IfIndex: snapshot.IPv6.IfIndex, Interface: snapshot.IPv6.Interface, Source: snapshot.IPv6.PreferredSrc}
	}
	return result
}

// managedSelected reports whether the role runs the managed selected-route
// backend: the writer is wired and the role opted in through its generated
// configuration.
func (d *recoveryDriver) managedSelected(role string) bool {
	return d.manager.managedSelected(role)
}

// WithdrawSelected is a thin adapter to the SelectedRouteManager exact
// selected withdrawal (08D1 §7.3).
func (d *recoveryDriver) WithdrawSelected(ctx context.Context, role string) error {
	if !d.managedSelected(role) {
		return nil
	}
	return d.withdrawRegistered(ctx, role)
}

// FreezeSelected closes the managed selected-route surface and captures the
// stable explicit ownership set for the Park step.
func (d *recoveryDriver) FreezeSelected(ctx context.Context, role string) error {
	if !d.managedSelected(role) {
		return nil
	}
	owned, generation, err := d.manager.selectedRoutes.Freeze(ctx, role)
	if err != nil {
		return err
	}
	d.mu.Lock()
	if d.frozenSelected == nil {
		d.frozenSelected = make(map[string][]routing.SelectedRoute)
	}
	d.frozenSelected[role] = owned
	d.mu.Unlock()
	product, _ := d.manager.product.Role(role)
	_ = d.manager.product.UpdateRoleResources(role, product.Endpoint, leshy.PublicationState{
		Published:  product.Publication.Published,
		Zone:       product.Publication.Zone,
		Interface:  product.Publication.Interface,
		Generation: generation,
		Families:   product.Validation.Families,
	}, product.Parking, product.Validation)
	return nil
}

// parkRegistered installs the proven parks through the SelectedRouteManager
// park transactions (08D1 §7.2) and publishes the derived ParkingState; the
// legacy parking.Manager is never consulted on the managed path.
func (d *recoveryDriver) parkRegistered(ctx context.Context, role string) error {
	if err := d.manager.selectedRoutes.ParkRegistered(ctx, role); err != nil {
		return err
	}
	state := d.manager.selectedRoutes.ParkingState(role)
	product, _ := d.manager.product.Role(role)
	_ = d.manager.product.UpdateRoleResources(role, product.Endpoint, product.Publication, state, product.Validation)
	return nil
}

// withdrawRegistered removes only the exact registered selected identities
// after every record's park is proven (08D1 §7.3): the park is then the
// winning same-prefix protection.
func (d *recoveryDriver) withdrawRegistered(ctx context.Context, role string) error {
	return d.manager.selectedRoutes.WithdrawSelected(ctx, role)
}

// RestoreSelected re-applies the registered destinations of the Ready
// families onto the current interface; parks stay until the exact
// restoration is observed.
func (d *recoveryDriver) RestoreSelected(ctx context.Context, role string) error {
	if !d.managedSelected(role) {
		return nil
	}
	product, _ := d.manager.product.Role(role)
	v4 := product.Validation.Families.IPv4.Ready
	v6 := product.Validation.Families.IPv6.Ready
	return d.manager.selectedRoutes.Restore(ctx, role, v4, v6)
}

// observeRegisteredRestoration proves the restored selected identity wins
// and retires the park exactly through the SelectedRouteManager (08D1 §7.5);
// anything still parked keeps the role recovering.
func (d *recoveryDriver) observeRegisteredRestoration(ctx context.Context, role string) error {
	err := d.manager.selectedRoutes.ObserveRestoration(ctx, role)
	state := d.manager.selectedRoutes.ParkingState(role)
	product, _ := d.manager.product.Role(role)
	_ = d.manager.product.UpdateRoleResources(role, product.Endpoint, product.Publication, state, product.Validation)
	if errors.Is(err, parking.ErrRoutesStillParked) {
		return err
	}
	return err
}

// UnfreezeSelected re-opens the role under a new route generation, always
// the last step of a managed recovery.
func (d *recoveryDriver) UnfreezeSelected(ctx context.Context, role string) error {
	if !d.managedSelected(role) {
		return nil
	}
	generation := d.manager.selectedRoutes.Unfreeze(role)
	product, _ := d.manager.product.Role(role)
	_ = d.manager.product.UpdateRoleResources(role, product.Endpoint, leshy.PublicationState{
		Published:  product.Publication.Published,
		Zone:       product.Publication.Zone,
		Interface:  product.Publication.Interface,
		Generation: generation,
		Families:   product.Validation.Families,
	}, product.Parking, product.Validation)
	return nil
}

// releaseManagedSelected retires the role's managed selected-route surface on
// an explicit disconnect or profile departure (AUD3, 2026-11-16 post-e7ec9c2
// audit §4.3): RetirePublication drains the in-flight ensures, retires the
// exact role/zone records, advances the invalidation generation once and
// leaves the selected admission frozen until a successful republish opens it
// again. The publication snapshot keeps the zone and the advanced generation
// while unpublished, which is what pinned Leshy needs to dirty its stale
// Verified key. On a retirement failure the selected admission stays frozen
// and the previous publication snapshot is kept — never publish
// PublicationState{} for a managed withdrawal.
func (d *recoveryDriver) releaseManagedSelected(ctx context.Context, role string) []error {
	var errs []error
	r, _, err := d.role(role)
	if err != nil {
		return []error{err}
	}
	zone := r.cfg.EffectiveEndpointPolicy().Zone
	if zone == "" {
		return []error{fmt.Errorf("role %q has no Leshy zone to retire", role)}
	}
	generation, err := d.manager.selectedRoutes.RetirePublication(ctx, role, zone)
	if err != nil {
		// Fail-closed: the admission stays frozen and the snapshot keeps the
		// previous identity, so no consumer can read this as a clean release.
		errs = append(errs, fmt.Errorf("retire the managed publication for %q: %w", role, err))
		return errs
	}
	product, _ := d.manager.product.Role(role)
	_ = d.manager.product.UpdateRoleResources(role, product.Endpoint, leshy.PublicationState{
		Published:  false,
		Zone:       zone,
		Generation: generation,
		Families:   product.Validation.Families,
	}, d.manager.selectedRoutes.ParkingState(role), product.Validation)
	return errs
}
