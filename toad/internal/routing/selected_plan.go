package routing

import (
	"fmt"
	"net/netip"
)

// Exact selected-route reconciliation rules shared by every platform
// (08D1 §3). The rules are pure so both platforms enforce one contract and
// the ownership decisions are unit-testable without a kernel.
//
// Trust boundary (§31.24): a "foreign" row is any same-prefix row whose
// complete kernel-exposed identity does not match a checkpoint-authorized
// Desired/Owned/Park identity for the current transaction state. A
// byte-identical privileged replacement of an owned row is inside the
// trusted-host boundary and is out of scope for provenance detection.

// SelectedRouteDesired is the route intent the controller normalizes into an
// exact identity. A zero Gateway selects the device route through IfIndex.
type SelectedRouteDesired struct {
	Role    string
	Prefix  netip.Prefix
	IfIndex int
	Gateway netip.Addr
}

// HandoverTargetKind identifies whether a protected handover installs the
// selected route on another role or drains it to the direct policy.
type HandoverTargetKind string

const (
	HandoverTargetRole                  HandoverTargetKind = "role"
	HandoverTargetDirect                HandoverTargetKind = "direct"
	HandoverTargetRestoreCommittedOwner HandoverTargetKind = "restore_committed_owner"
)

const HandoverRecoveryRestoreCommittedOwner = "restore_committed_owner"

// IsSourceOnly reports target kinds that carry no second route identity. A
// direct target drains the source route; restore_committed_owner keeps the
// source as the committed policy owner and only authorizes its exact restore.
func (kind HandoverTargetKind) IsSourceOnly() bool {
	return kind == HandoverTargetDirect || kind == HandoverTargetRestoreCommittedOwner
}

// HandoverParkAuthorization is the durable, operation-scoped proof that a
// selected bypass route may be installed beside the source owner's park, or
// drained to direct while the same source park protects it. It is accepted
// only by the optional handover APIs; ordinary reconciliation never consumes it.
type HandoverParkAuthorization struct {
	OperationID                    string
	ActivationID                   string
	ModeGeneration                 uint64
	Zone                           string
	SourceZone                     string
	Prefix                         netip.Prefix
	LookupDestination              netip.Addr
	SourceRole                     string
	TargetKind                     HandoverTargetKind
	TargetRole                     string
	RecoveryAction                 string
	PermitRevision                 uint64
	SourceIdentity                 SelectedRouteIdentity
	ParkIdentity                   SelectedParkIdentity
	TargetIdentity                 SelectedRouteIdentity
	RestoreIdentity                SelectedRouteIdentity
	RestoreToadGeneration          uint64
	SourceRouteAbsent              bool
	SourceRouteConfirmed           bool
	ParkRemovalAfterRestorePending bool
	RollbackPending                bool
	WriteAction                    HandoverRouteWriteAction
}

// CommittedOwnerRestoreIdentity returns the exact route identity authorized
// for source restoration. Legacy journals restore SourceIdentity; schema-6
// rebind journals carry the current TUN identity separately.
func (a HandoverParkAuthorization) CommittedOwnerRestoreIdentity() SelectedRouteIdentity {
	if a.RestoreIdentity != (SelectedRouteIdentity{}) {
		return a.RestoreIdentity
	}
	return a.SourceIdentity
}

// SelectedRouteHandoverHold is a deny-only reservation for the exact native
// route and park identities from a completed all-off drain. It contains no
// write action and cannot authorize route installation, removal, or park
// mutation. OperationID names the currently journaled owner of the hold;
// OriginOperationID preserves the journal that proved the drain.
type SelectedRouteHandoverHold struct {
	OperationID       string
	OriginOperationID string
	StopRequestID     string
	Revision          uint64
	ActivationID      string
	ModeGeneration    uint64
	Zone              string
	SourceZone        string
	SourceRole        string
	TargetKind        HandoverTargetKind
	TargetRole        string
	Entries           []SelectedRouteHandoverHoldEntry
}

// SelectedRouteHandoverHoldEntry is the exact native key protected by a
// deny-only hold. The identities are evidence for blocking and verification;
// they are not route-write permits.
type SelectedRouteHandoverHoldEntry struct {
	Prefix         netip.Prefix
	Source         SelectedRouteSource
	SourceIdentity SelectedRouteIdentity
	ParkIdentity   SelectedParkIdentity
	TargetIdentity SelectedRouteIdentity
}

func (h SelectedRouteHandoverHold) Validate() error {
	sourceOnly := h.TargetKind.IsSourceOnly()
	if h.OperationID == "" || h.OriginOperationID == "" || h.StopRequestID == "" ||
		h.Revision == 0 || h.ActivationID == "" || h.ModeGeneration == 0 ||
		h.Zone == "" || h.SourceZone == "" || h.SourceRole == "" ||
		(sourceOnly && h.TargetRole != "") || (!sourceOnly && h.TargetRole == "") {
		return fmt.Errorf("selected-route handover hold has incomplete identity")
	}
	if h.TargetKind != HandoverTargetDirect && h.TargetKind != HandoverTargetRole {
		return fmt.Errorf("selected-route handover hold has invalid target kind %q", h.TargetKind)
	}
	if len(h.Entries) == 0 {
		return fmt.Errorf("selected-route handover hold has no native keys")
	}
	previous := netip.Prefix{}
	for i, entry := range h.Entries {
		if !entry.Prefix.IsValid() || entry.Prefix != entry.Prefix.Masked() ||
			(i > 0 && entry.Prefix.Compare(previous) <= 0) {
			return fmt.Errorf("selected-route handover hold entries are not canonical, unique and sorted")
		}
		previous = entry.Prefix
		if entry.Source != SelectedDNS && entry.Source != SelectedStatic {
			return fmt.Errorf("selected-route handover hold source for %s is unknown", entry.Prefix)
		}
		if err := entry.SourceIdentity.Validate(entry.Prefix); err != nil {
			return fmt.Errorf("selected-route handover hold source for %s: %w", entry.Prefix, err)
		}
		if err := entry.ParkIdentity.Validate(entry.Prefix); err != nil {
			return fmt.Errorf("selected-route handover hold park for %s: %w", entry.Prefix, err)
		}
		if sourceOnly {
			if entry.TargetIdentity != (SelectedRouteIdentity{}) {
				return fmt.Errorf("source-only handover hold for %s contains a target identity", entry.Prefix)
			}
		} else {
			if err := entry.TargetIdentity.Validate(entry.Prefix); err != nil {
				return fmt.Errorf("selected-route handover hold target for %s: %w", entry.Prefix, err)
			}
			if entry.SourceIdentity == entry.TargetIdentity {
				return fmt.Errorf("selected-route handover hold for %s has indistinguishable source and target", entry.Prefix)
			}
		}
	}
	return nil
}

type HandoverRouteWriteAction string

const (
	HandoverWriteSourceWithdraw               HandoverRouteWriteAction = "source_withdraw"
	HandoverWriteTargetInstall                HandoverRouteWriteAction = "target_install"
	HandoverWriteTargetRemove                 HandoverRouteWriteAction = "target_remove"
	HandoverWriteSourceRestore                HandoverRouteWriteAction = "source_restore"
	HandoverWriteSourceParkRemoveAfterRestore HandoverRouteWriteAction = "source_park_remove_after_restore"
)

// SelectedKernelRowKind projects a same-prefix kernel row into exactly one
// of three classes. Any row that cannot be projected becomes Foreign and is
// never dropped (§3): the planner treats it as an unconditional conflict.
type SelectedKernelRowKind string

const (
	SelectedKernelRoute   SelectedKernelRowKind = "route"
	SelectedKernelPark    SelectedKernelRowKind = "park"
	SelectedKernelForeign SelectedKernelRowKind = "foreign"
)

// SelectedKernelRow is the neutral exact view of one same-prefix kernel row.
// For Kind==SelectedKernelRoute, Route validates against the prefix and Park
// is zero; for Kind==SelectedKernelPark the mirror holds. Description carries
// a stable diagnostic for foreign rows.
type SelectedKernelRow struct {
	Kind        SelectedKernelRowKind
	Route       SelectedRouteIdentity
	Park        SelectedParkIdentity
	Description string
	// MayBeSelectedWriter identifies rows in the platform writer's protocol
	// class. It is only a candidate signal: exact checkpoint/journal identity
	// is still required before treating a row as owned.
	MayBeSelectedWriter bool
}

// SelectedReconcileResult reports what one selected-route reconciliation
// did and the exact identity proven by read-back (08D1 section 4).
type SelectedReconcileResult struct {
	Mutated  bool
	Verified SelectedRouteIdentity
}

// SelectedParkReconcileResult is the managed-park mirror.
type SelectedParkReconcileResult struct {
	Mutated  bool
	Verified SelectedParkIdentity
}

// SelectedRouteInvalidationKind classifies one native route event
// (08D1 section 4; the observation Sequence of 31.9 rides on the struct).
type SelectedRouteInvalidationKind string

const (
	SelectedInvalidatePrefix    SelectedRouteInvalidationKind = "prefix"
	SelectedInvalidateInterface SelectedRouteInvalidationKind = "interface"
	SelectedInvalidateFull      SelectedRouteInvalidationKind = "full"
)

// SelectedRouteInvalidation is one native observer event. Sequence is the
// monotonically increasing process-wide observation counter (08D1 §31.9):
// the platform increments it before enqueueing, overflow is fatal (never
// wrapped), and the manager's fast path requires
// processedObservationSequence == CurrentSelectedRouteSequence.
type SelectedRouteInvalidation struct {
	Kind     SelectedRouteInvalidationKind
	Prefix   netip.Prefix
	IfIndex  int
	Sequence uint64
}

// SelectedReconcileAction is the planner verdict for the selected route.
type SelectedReconcileAction int

const (
	SelectedActionNone SelectedReconcileAction = iota
	SelectedActionAdd
	SelectedActionReplace
)

// SelectedRowMatchesIdentity reports whether a projected row is exactly the
// given selected identity.
func SelectedRowMatchesIdentity(row SelectedKernelRow, identity SelectedRouteIdentity) bool {
	return row.Kind == SelectedKernelRoute && row.Route == identity
}

// SelectedParkMatchesIdentity reports whether a projected row is exactly the
// given park identity.
func SelectedParkMatchesIdentity(row SelectedKernelRow, identity SelectedParkIdentity) bool {
	return row.Kind == SelectedKernelPark && row.Park == identity
}

// PlanSelectedRoute classifies the same-prefix kernel rows for one registry
// record and returns the reconciliation verdict (§3 rules in order). A nil
// record means the prefix is not ours: every existing row is foreign.
func PlanSelectedRoute(rows []SelectedKernelRow, record *SelectedRoute) (SelectedReconcileAction, error) {
	if record == nil {
		if len(rows) == 0 {
			return SelectedActionAdd, nil
		}
		return 0, fmt.Errorf("prefix conflicts with %d foreign row(s): no registry record owns it", len(rows))
	}
	if record.State == SelectedRetiring {
		return 0, fmt.Errorf("selected route %s is retiring; retirement owns its cleanup", record.Prefix)
	}

	var desiredCount, ownedCount int
	for _, row := range rows {
		// Rule 0: any foreign row is an unconditional conflict.
		if row.Kind == SelectedKernelForeign {
			return 0, fmt.Errorf("prefix conflicts with a foreign row: %s", row.Description)
		}
		if row.Kind == SelectedKernelPark {
			// Park-row recognition is state-dependent and exact (§3): only
			// checkpoint-authorized park rows may coexist; they are excluded
			// from the selected-route classification and never satisfy the
			// selected Desired or count as selected Owned.
			if !parkRowAuthorized(row, record) {
				return 0, fmt.Errorf("prefix conflicts with an unauthorized park row: %s", row.Description)
			}
			continue
		}
		// Kind == route: classify as Desired exact, previous Owned exact, or
		// foreign.
		switch {
		case SelectedRowMatchesIdentity(row, record.Desired):
			desiredCount++
		case record.Owned != nil && SelectedRowMatchesIdentity(row, *record.Owned):
			ownedCount++
		default:
			return 0, fmt.Errorf("prefix conflicts with a foreign row: %s", row.Description)
		}
	}

	// Rule 1: more than one Desired-exact row is a conflict.
	if desiredCount > 1 {
		return 0, fmt.Errorf("prefix has %d identical desired rows", desiredCount)
	}
	// Rule 8/9: with no Owned proof, every existing selected row is foreign
	// except a durable Applying record may adopt exactly its Desired.
	if record.Owned == nil && ownedCount == 0 && desiredCount > 0 {
		if record.State != SelectedApplying {
			return 0, fmt.Errorf("prefix has an unauthorized existing row: %q state may not adopt it", record.State)
		}
	}
	// Rules 3-6.
	switch {
	case desiredCount == 1 && ownedCount == 0:
		return SelectedActionNone, nil
	case desiredCount == 0 && ownedCount == 0:
		return SelectedActionAdd, nil
	case desiredCount == 0 && ownedCount > 0:
		return SelectedActionReplace, nil
	default: // desiredCount >= 1 && ownedCount > 0: clean the stale Owned.
		return SelectedActionReplace, nil
	}
}

// PlanTransferredSelectedRoute applies the narrow handover exception: the
// exact source route must be absent, the exact journal-authorized park must
// still be present, and every selected row must be the target's exact Desired
// (or its exact previous Owned). The ordinary planner remains unchanged.
func PlanTransferredSelectedRoute(rows []SelectedKernelRow, record *SelectedRoute, auth HandoverParkAuthorization) (SelectedReconcileAction, error) {
	if record == nil {
		return 0, fmt.Errorf("transferred selected route has no target registry record")
	}
	if auth.OperationID == "" || auth.ActivationID == "" || !auth.SourceRouteAbsent {
		return 0, fmt.Errorf("transferred selected route has incomplete durable authorization")
	}
	if auth.Zone != "bypass" || record.Zone != auth.Zone || auth.Prefix != record.Prefix ||
		auth.TargetRole == "" || auth.SourceRole == "" || auth.SourceRole == auth.TargetRole ||
		record.Role != auth.TargetRole || record.Prefix != record.Prefix.Masked() {
		return 0, fmt.Errorf("transferred selected route authorization does not match the target record")
	}
	if err := auth.SourceIdentity.Validate(auth.Prefix); err != nil {
		return 0, fmt.Errorf("handover source identity is invalid: %w", err)
	}
	if err := auth.ParkIdentity.Validate(auth.Prefix); err != nil {
		return 0, fmt.Errorf("handover park identity is invalid: %w", err)
	}
	if err := auth.TargetIdentity.Validate(auth.Prefix); err != nil {
		return 0, fmt.Errorf("handover target identity is invalid: %w", err)
	}
	if auth.TargetIdentity != record.Desired {
		return 0, fmt.Errorf("handover target identity differs from the registry Desired")
	}
	if record.State == SelectedRetiring {
		return 0, fmt.Errorf("selected route %s is retiring; retirement owns its cleanup", record.Prefix)
	}

	parkCount, desiredCount := 0, 0
	for _, row := range rows {
		switch row.Kind {
		case SelectedKernelForeign:
			return 0, fmt.Errorf("transferred prefix conflicts with a foreign row: %s", row.Description)
		case SelectedKernelPark:
			if !SelectedParkMatchesIdentity(row, auth.ParkIdentity) {
				return 0, fmt.Errorf("transferred prefix has an unauthorized park row: %s", row.Description)
			}
			parkCount++
		case SelectedKernelRoute:
			if SelectedRowMatchesIdentity(row, auth.SourceIdentity) {
				return 0, fmt.Errorf("handover source route %s is still present", auth.Prefix)
			}
			switch {
			case SelectedRowMatchesIdentity(row, record.Desired):
				desiredCount++
			case record.Owned != nil && SelectedRowMatchesIdentity(row, *record.Owned):
				return 0, fmt.Errorf("transferred target prefix retains a stale owned route")
			default:
				return 0, fmt.Errorf("transferred prefix conflicts with an unauthorized forwarding row: %s", row.Description)
			}
		default:
			return 0, fmt.Errorf("transferred prefix has an unknown kernel row kind %q", row.Kind)
		}
	}
	if parkCount != 1 {
		return 0, fmt.Errorf("handover park %s is not present exactly once", auth.Prefix)
	}
	if desiredCount > 1 {
		return 0, fmt.Errorf("transferred target route %s is present more than once", auth.Prefix)
	}
	if desiredCount == 1 {
		return SelectedActionNone, nil
	}
	return SelectedActionAdd, nil
}

// parkRowAuthorized decides whether a kernel park row may coexist with the
// record under the persisted park transaction state (§3).
func parkRowAuthorized(row SelectedKernelRow, record *SelectedRoute) bool {
	park := record.Park
	if park == nil {
		// Rule: record.Park == nil — every park row is foreign.
		return false
	}
	switch park.State {
	case SelectedParkPending:
		// Exact previous Park.Owned is recognized (it was verified before
		// this Pending transaction). A distinct exact Park.Desired is
		// foreign because the new mutation was not authorized; with nil
		// Park.Owned every park row is foreign.
		return park.Owned != nil && SelectedParkMatchesIdentity(row, *park.Owned)
	case SelectedParkApplying:
		// A row equal to Park.Desired is adoptable; a row equal to previous
		// Park.Owned is recognized previous ownership; anything else is
		// foreign.
		return SelectedParkMatchesIdentity(row, park.Desired) ||
			(park.Owned != nil && SelectedParkMatchesIdentity(row, *park.Owned))
	case SelectedParkActive:
		// Only a row equal to Park.Owned (which checkpoint validation
		// requires to equal Park.Desired) is the authorized current park.
		return park.Owned != nil && SelectedParkMatchesIdentity(row, *park.Owned)
	case SelectedParkRetiring:
		// Exact Park.Owned is a retirement candidate; exact Park.Desired is
		// an additional retirement candidate only when RetireDesired=true.
		if park.Owned != nil && SelectedParkMatchesIdentity(row, *park.Owned) {
			return true
		}
		return park.RetireDesired && SelectedParkMatchesIdentity(row, park.Desired)
	default:
		return false
	}
}
