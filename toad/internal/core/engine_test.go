package core

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/smollgreymouse/kikimora/toad/internal/netstate"
	"github.com/smollgreymouse/kikimora/toad/internal/parking"
	"github.com/smollgreymouse/kikimora/toad/internal/toadctl"
)

type recordingDriver struct {
	steps   []RecoveryStep
	fail    RecoveryStep
	failErr error
}

func (d *recordingDriver) call(step RecoveryStep) error {
	d.steps = append(d.steps, step)
	if d.fail == step {
		if d.failErr != nil {
			return d.failErr
		}
		return errors.New("driver failure")
	}
	return nil
}
func (d *recordingDriver) ObserveRoutes(context.Context, string) error {
	return d.call(RecoveryObserveRoutes)
}
func (d *recordingDriver) Park(context.Context, string) error     { return d.call(RecoveryPark) }
func (d *recordingDriver) Withdraw(context.Context, string) error { return d.call(RecoveryWithdraw) }
func (d *recordingDriver) Quiesce(context.Context, string) error  { return d.call(RecoveryQuiesce) }
func (d *recordingDriver) ApplyEndpoint(context.Context, string) error {
	return d.call(RecoveryApplyEndpoint)
}
func (d *recordingDriver) Rebind(context.Context, string) error { return d.call(RecoveryRebind) }
func (d *recordingDriver) StartTransport(context.Context, string) error {
	return d.call(RecoveryStartTransport)
}
func (d *recordingDriver) ReloadConfig(context.Context, string) error {
	return d.call(RecoveryReloadConfig)
}
func (d *recordingDriver) Validate(context.Context, string) error { return d.call(RecoveryValidate) }
func (d *recordingDriver) Publish(context.Context, string) error  { return d.call(RecoveryPublish) }
func (d *recordingDriver) ResyncLeshy(context.Context, string) error {
	return d.call(RecoveryResyncLeshy)
}
func (d *recordingDriver) ObserveRestoration(context.Context, string) error {
	return d.call(RecoveryObserveRestore)
}
func (d *recordingDriver) FreezeSelected(context.Context, string) error {
	return d.call(RecoveryFreezeSelected)
}

func (d *recordingDriver) WithdrawSelected(context.Context, string) error {
	return nil
}
func (d *recordingDriver) RestoreSelected(context.Context, string) error {
	return d.call(RecoveryRestoreSelected)
}
func (d *recordingDriver) UnfreezeSelected(context.Context, string) error {
	return d.call(RecoveryUnfreezeSelected)
}
func (d *recordingDriver) ReleaseResources(context.Context, string) error {
	return d.call(releaseResourcesStep)
}

// releaseResourcesStep is a teardown op outside the recovery transaction
// order; the engine never issues it, only an explicit disconnect does.
const releaseResourcesStep RecoveryStep = "release-resources"

func TestEngineRunsDriverInFailClosedOrder(t *testing.T) {
	c := NewController([]RoleSpec{{ID: "one"}})
	if err := c.SetRoleDesired(context.Background(), "one", true); err != nil {
		t.Fatal(err)
	}
	c.SetUnderlay(netstate.Snapshot{IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"}}, netstate.ChangeInitial)
	d := &recordingDriver{}
	if err := (Engine{Controller: c, Driver: d}).Recover(context.Background(), "one", 2, 4); err != nil {
		t.Fatal(err)
	}
	if len(d.steps) != len(RecoverySequence()) || c.Snapshot().Roles["one"].State != RoleReady {
		t.Fatalf("recovery was not committed: steps=%v state=%#v", d.steps, c.Snapshot().Roles["one"])
	}
}

func TestEngineLeavesFailureStateAtFailedStep(t *testing.T) {
	c := NewController([]RoleSpec{{ID: "one"}})
	if err := c.SetRoleDesired(context.Background(), "one", true); err != nil {
		t.Fatal(err)
	}
	c.SetUnderlay(netstate.Snapshot{IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"}}, netstate.ChangeInitial)
	d := &recordingDriver{fail: RecoveryPublish}
	if err := (Engine{Controller: c, Driver: d}).Recover(context.Background(), "one", 2, 4); err == nil {
		t.Fatal("driver failure was swallowed")
	}
	role := c.Snapshot().Roles["one"]
	if role.State != RoleFailed || role.Recovery.Step != RecoveryPublish {
		t.Fatalf("failed step was not exposed: %#v", role)
	}
}

func TestEngineKeepsMissingEndpointFamilyRecovering(t *testing.T) {
	c := NewController([]RoleSpec{{ID: "one"}})
	if err := c.SetRoleDesired(context.Background(), "one", true); err != nil {
		t.Fatal(err)
	}
	c.SetUnderlay(netstate.Snapshot{
		Epoch: 1,
		IPv6:  &netstate.Path{Family: 6, IfIndex: 2, Interface: "eth0"},
	}, netstate.ChangeInitial)
	d := &recordingDriver{
		fail:    RecoveryApplyEndpoint,
		failErr: ErrUnderlayPathUnavailable,
	}
	err := (Engine{Controller: c, Driver: d}).Recover(context.Background(), "one", 1, 1)
	if !errors.Is(err, ErrUnderlayPathUnavailable) {
		t.Fatalf("Recover error = %v, want ErrUnderlayPathUnavailable", err)
	}
	role := c.Snapshot().Roles["one"]
	if role.State != RoleRecovering || role.Recovery.Step != RecoveryApplyEndpoint {
		t.Fatalf("temporary address-family gap became terminal: %#v", role)
	}
	if role.Recovery.LastError == "" {
		t.Fatal("transient underlay error was not exposed in recovery state")
	}
}

func TestEngineKeepsPendingEndpointResolutionRecovering(t *testing.T) {
	c := NewController([]RoleSpec{{ID: "one"}})
	if err := c.SetRoleDesired(context.Background(), "one", true); err != nil {
		t.Fatal(err)
	}
	c.SetUnderlay(netstate.Snapshot{
		Epoch: 1,
		IPv4:  &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"},
	}, netstate.ChangeInitial)
	d := &recordingDriver{
		fail:    RecoveryApplyEndpoint,
		failErr: ErrEndpointResolutionPending,
	}
	err := (Engine{Controller: c, Driver: d}).Recover(context.Background(), "one", 1, 1)
	if !errors.Is(err, ErrEndpointResolutionPending) {
		t.Fatalf("Recover error = %v, want ErrEndpointResolutionPending", err)
	}
	role := c.Snapshot().Roles["one"]
	if role.State != RoleRecovering || role.Recovery.Step != RecoveryApplyEndpoint {
		t.Fatalf("temporary resolver outage became terminal: %#v", role)
	}
}

func TestEngineKeepsAsyncFullRestartStarting(t *testing.T) {
	c := NewController([]RoleSpec{{ID: "one"}})
	if err := c.SetRoleDesired(context.Background(), "one", true); err != nil {
		t.Fatal(err)
	}
	c.SetUnderlay(netstate.Snapshot{IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"}}, netstate.ChangeInitial)
	d := &recordingDriver{fail: RecoveryStartTransport, failErr: ErrToadRestartPending}
	err := (Engine{Controller: c, Driver: d}).Recover(context.Background(), "one", 2, 1)
	if !errors.Is(err, ErrToadRestartPending) {
		t.Fatalf("Recover error = %v, want ErrToadRestartPending", err)
	}
	role := c.Snapshot().Roles["one"]
	if role.State != RoleStarting || role.Recovery.Step != RecoveryStartTransport {
		t.Fatalf("async restart was exposed as failure: %#v", role)
	}
	want := []RecoveryStep{
		RecoveryObserveRoutes, RecoveryPark, RecoveryWithdraw, RecoveryQuiesce,
		RecoveryApplyEndpoint, RecoveryStartTransport,
	}
	if !reflect.DeepEqual(d.steps, want) {
		t.Fatalf("recovery continued after asynchronous restart: got=%v want=%v", d.steps, want)
	}
}

func TestEngineKeepsRoleRecoveringWhileRoutesRemainParked(t *testing.T) {
	c := NewController([]RoleSpec{{ID: "one"}})
	if err := c.SetRoleDesired(context.Background(), "one", true); err != nil {
		t.Fatal(err)
	}
	c.SetUnderlay(netstate.Snapshot{IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"}}, netstate.ChangeInitial)
	d := &recordingDriver{fail: RecoveryObserveRestore, failErr: parking.ErrRoutesStillParked}
	err := (Engine{Controller: c, Driver: d}).Recover(context.Background(), "one", 2, 1)
	if !errors.Is(err, parking.ErrRoutesStillParked) {
		t.Fatalf("Recover error = %v, want ErrRoutesStillParked", err)
	}
	role := c.Snapshot().Roles["one"]
	if role.State != RoleRecovering || role.Recovery.Step != RecoveryObserveRestore {
		t.Fatalf("parked routes did not keep role recovering: %#v", role)
	}
}

func TestEngineKeepsTransientValidationRecovering(t *testing.T) {
	c := NewController([]RoleSpec{{ID: "one"}})
	if err := c.SetRoleDesired(context.Background(), "one", true); err != nil {
		t.Fatal(err)
	}
	c.SetUnderlay(netstate.Snapshot{Epoch: 1, IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"}}, netstate.ChangeInitial)
	c.ObserveToad("one", toadctl.Snapshot{
		Generation: 1,
		Revision:   1,
		State:      "online",
		RouteReady: true,
		Capabilities: toadctl.Capabilities{
			Validate:                   true,
			RestartTransportKeepingTUN: true,
		},
	})
	token, ok := c.BeginValidation("one")
	if !ok {
		t.Fatal("initial validation did not begin")
	}
	if !c.CompleteValidation(token, toadctl.ValidationResult{Healthy: true, State: "ready"}) {
		t.Fatal("initial validation did not commit")
	}
	c.SetUnderlay(netstate.Snapshot{Epoch: 2, IPv4: &netstate.Path{Family: 4, IfIndex: 3, Interface: "eth1"}}, netstate.ChangeInterface)

	d := &recordingDriver{fail: RecoveryValidate, failErr: ErrValidationPending}
	err := (Engine{Controller: c, Driver: d}).Recover(context.Background(), "one", 1, 2)
	if !errors.Is(err, ErrValidationPending) {
		t.Fatalf("Recover error = %v, want ErrValidationPending", err)
	}
	role := c.Snapshot().Roles["one"]
	if role.State != RoleRecovering || role.Recovery.Step != RecoveryValidate {
		t.Fatalf("transient validation became terminal: %#v", role)
	}
	for _, step := range d.steps {
		if step == RecoveryPublish || step == RecoveryObserveRestore {
			t.Fatalf("recovery continued past pending validation: %v", d.steps)
		}
	}
}

func TestCompleteValidationDeferredReadyRetainsHealthyProof(t *testing.T) {
	c := NewController([]RoleSpec{{ID: "one"}})
	if err := c.SetRoleDesired(context.Background(), "one", true); err != nil {
		t.Fatal(err)
	}
	c.SetUnderlay(netstate.Snapshot{Epoch: 3, IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"}}, netstate.ChangeInitial)
	c.ObserveToad("one", toadctl.Snapshot{Generation: 7, Revision: 1, State: "online", RouteReady: true})
	token, ok := c.BeginValidation("one")
	if !ok {
		t.Fatal("validation did not begin")
	}
	result := toadctl.ValidationResult{Healthy: true, State: "ready"}
	if !c.CompleteValidationDeferredReady(token, result) {
		t.Fatal("deferred-ready validation did not commit")
	}
	role, ok := c.Role("one")
	if !ok || role.State != RoleRecovering || !role.Validation.Healthy || role.ValidatedEpoch != 3 || role.LastError != "" {
		t.Fatalf("healthy validation escaped the recovery reservation: %#v", role)
	}
}

func TestEngineUsesStableTunnelRestartCapability(t *testing.T) {
	c := NewController([]RoleSpec{{ID: "one"}})
	if err := c.SetRoleDesired(context.Background(), "one", true); err != nil {
		t.Fatal(err)
	}
	c.SetUnderlay(netstate.Snapshot{Epoch: 1, IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"}}, netstate.ChangeInitial)
	c.ObserveToad("one", toadctl.Snapshot{
		Generation: 1,
		Revision:   1,
		State:      "online",
		RouteReady: true,
		Capabilities: toadctl.Capabilities{
			Validate:                   true,
			RestartTransportKeepingTUN: true,
		},
	})
	token, ok := c.BeginValidation("one")
	if !ok {
		t.Fatal("current validation did not begin")
	}
	if !c.CompleteValidation(token, toadctl.ValidationResult{Healthy: true, State: "ready"}) {
		t.Fatal("current validation did not commit")
	}
	c.SetUnderlay(netstate.Snapshot{Epoch: 2, IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth1"}}, netstate.ChangeInterface)
	d := &recordingDriver{}
	if err := (Engine{Controller: c, Driver: d}).Recover(context.Background(), "one", 2, 2); err != nil {
		t.Fatal(err)
	}
	want := RecoverySequenceForAction(ActionRestartTransport)
	if !reflect.DeepEqual(d.steps, want) {
		t.Fatalf("stable-TUN capability did not select minimal recovery: got=%v want=%v", d.steps, want)
	}
}

func TestManagedRecoveryRunsFreezeRestoreUnfreezeInOrder(t *testing.T) {
	c := NewController([]RoleSpec{{ID: "one"}})
	if err := c.SetRoleDesired(context.Background(), "one", true); err != nil {
		t.Fatal(err)
	}
	c.SetUnderlay(netstate.Snapshot{IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"}}, netstate.ChangeInitial)
	driver := &recordingDriver{}
	managed := true
	engine := Engine{
		Controller:            c,
		Driver:                driver,
		ManagedSelectedRoutes: func(string) bool { return managed },
	}
	if err := engine.Recover(context.Background(), "one", 2, 4); err != nil {
		t.Fatal(err)
	}
	want := []RecoveryStep{
		RecoveryFreezeSelected,
		RecoveryObserveRoutes,
		RecoveryPark,
		RecoveryWithdraw,
		RecoveryQuiesce,
		RecoveryApplyEndpoint,
		RecoveryStartTransport,
		RecoveryValidate,
		RecoveryRestoreSelected,
		RecoveryObserveRestore,
		RecoveryPublish,
		RecoveryResyncLeshy,
		RecoveryUnfreezeSelected,
	}
	if len(driver.steps) != len(want) {
		t.Fatalf("managed order mismatch:\n got %v\nwant %v", driver.steps, want)
	}
	for i := range want {
		if driver.steps[i] != want[i] {
			t.Fatalf("step %d: got %s, want %s", i, driver.steps[i], want[i])
		}
	}
}

func TestManagedReplacementContinuationFinalizesAtUnfreezeStep(t *testing.T) {
	c := NewController([]RoleSpec{{ID: "one"}})
	if err := c.SetRoleDesired(context.Background(), "one", true); err != nil {
		t.Fatal(err)
	}
	c.SetUnderlay(netstate.Snapshot{Epoch: 4, IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"}}, netstate.ChangeInitial)
	c.SetRecovery("one", RecoveryState{Operation: 9, Epoch: 4}, RoleRecovering, "replacement pending")
	driver := &recordingDriver{}
	engine := Engine{
		Controller:            c,
		Driver:                driver,
		ManagedSelectedRoutes: func(string) bool { return true },
	}
	finalizeCalls := 0
	err := engine.RecoverManagedReplacementDeferredReady(context.Background(), "one", 9, 4,
		func(_ context.Context, role string) error {
			finalizeCalls++
			if role != "one" {
				t.Fatalf("finalizer role = %q, want one", role)
			}
			wantBeforeFinalize := []RecoveryStep{
				RecoveryValidate,
				RecoveryRestoreSelected,
				RecoveryObserveRestore,
				RecoveryPublish,
				RecoveryResyncLeshy,
			}
			if !reflect.DeepEqual(driver.steps, wantBeforeFinalize) {
				t.Fatalf("finalizer ran before ordered tail: got=%v want=%v", driver.steps, wantBeforeFinalize)
			}
			current, ok := c.Role(role)
			if !ok || current.State != RoleRecovering {
				t.Fatalf("role state before atomic finalizer = %#v, want Recovering", current)
			}
			if !c.SetRecovery(role, current.Recovery, RoleReady, "managed replacement finalized") {
				t.Fatal("finalizer could not commit Ready")
			}
			return nil
		})
	if err != nil {
		t.Fatalf("replacement continuation: %v", err)
	}
	if finalizeCalls != 1 {
		t.Fatalf("atomic finalizer calls = %d, want 1", finalizeCalls)
	}
	want := []RecoveryStep{
		RecoveryValidate,
		RecoveryRestoreSelected,
		RecoveryObserveRestore,
		RecoveryPublish,
		RecoveryResyncLeshy,
	}
	if !reflect.DeepEqual(driver.steps, want) {
		t.Fatalf("replacement continuation driver steps = %v, want %v", driver.steps, want)
	}
	role, ok := c.Role("one")
	if !ok || role.State != RoleReady {
		t.Fatalf("atomic finalizer result was overwritten: %#v", role)
	}
}

func TestManagedReplacementFinalizationFailureKeepsRecoveryState(t *testing.T) {
	c := NewController([]RoleSpec{{ID: "one"}})
	if err := c.SetRoleDesired(context.Background(), "one", true); err != nil {
		t.Fatal(err)
	}
	c.SetUnderlay(netstate.Snapshot{Epoch: 5, IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"}}, netstate.ChangeInitial)
	c.SetRecovery("one", RecoveryState{Operation: 10, Epoch: 5}, RoleRecovering, "replacement pending")
	driver := &recordingDriver{}
	finalizerFailed := false
	engine := Engine{
		Controller:            c,
		Driver:                driver,
		ManagedSelectedRoutes: func(string) bool { return true },
		Cancelled:             func() bool { return finalizerFailed },
	}
	err := engine.RecoverManagedReplacementDeferredReady(context.Background(), "one", 10, 5,
		func(_ context.Context, role string) error {
			current, ok := c.Role(role)
			if !ok || current.State != RoleRecovering {
				t.Fatalf("role state before failed finalizer = %#v, want Recovering", current)
			}
			finalizerFailed = true
			return errors.New("selected-route proof rejected")
		})
	if err == nil {
		t.Fatal("finalizer failure was swallowed")
	}
	role, ok := c.Role("one")
	if !ok || role.State != RoleRecovering {
		t.Fatalf("failed finalization must remain Recovering: %#v", role)
	}
	want := []RecoveryStep{
		RecoveryValidate,
		RecoveryRestoreSelected,
		RecoveryObserveRestore,
		RecoveryPublish,
		RecoveryResyncLeshy,
	}
	if !reflect.DeepEqual(driver.steps, want) {
		t.Fatalf("finalization failure ran unexpected driver steps: got=%v want=%v", driver.steps, want)
	}
}

func TestLegacyRecoveryKeepsItsOrderWhenNotManaged(t *testing.T) {
	c := NewController([]RoleSpec{{ID: "one"}})
	if err := c.SetRoleDesired(context.Background(), "one", true); err != nil {
		t.Fatal(err)
	}
	c.SetUnderlay(netstate.Snapshot{IPv4: &netstate.Path{Family: 4, IfIndex: 2, Interface: "eth0"}}, netstate.ChangeInitial)
	driver := &recordingDriver{}
	engine := Engine{
		Controller:            c,
		Driver:                driver,
		ManagedSelectedRoutes: func(string) bool { return false },
	}
	if err := engine.Recover(context.Background(), "one", 2, 4); err != nil {
		t.Fatal(err)
	}
	for _, step := range []RecoveryStep{RecoveryFreezeSelected, RecoveryRestoreSelected, RecoveryUnfreezeSelected} {
		for _, ran := range driver.steps {
			if ran == step {
				t.Fatalf("legacy recovery must not run %s", step)
			}
		}
	}
	if driver.steps[0] != RecoveryObserveRoutes || driver.steps[len(driver.steps)-1] != RecoveryObserveRestore {
		t.Fatalf("legacy order changed: %v", driver.steps)
	}
}
