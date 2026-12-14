package control

import (
	"testing"
)

func TestAllOffDurableDesiredReconciled(t *testing.T) {
	roleA := map[string]bool{"role-a": false}
	roleAandB := map[string]bool{"role-a": false, "role-b": false}
	cases := []struct {
		name         string
		durable      PersistedDesiredState
		desired      PersistedDesiredState
		wantRepaired bool
	}{
		{"a promoted disabled role is added to the durable state",
			PersistedDesiredState{ActiveProfile: "default", Roles: roleA},
			PersistedDesiredState{ActiveProfile: "default", Roles: roleAandB},
			true},
		{"an enabled in-memory role is never added",
			PersistedDesiredState{ActiveProfile: "default", Roles: roleA},
			PersistedDesiredState{ActiveProfile: "default", Roles: map[string]bool{"role-a": false, "role-b": true}},
			false},
		{"a role the durable state enabled stays a mismatch",
			PersistedDesiredState{ActiveProfile: "default", Roles: map[string]bool{"role-a": true}},
			PersistedDesiredState{ActiveProfile: "default", Roles: map[string]bool{"role-a": false, "role-b": false}},
			false},
		{"another active profile stays a mismatch",
			PersistedDesiredState{ActiveProfile: "work", Roles: roleA},
			PersistedDesiredState{ActiveProfile: "default", Roles: roleAandB},
			false},
	}
	for _, testCase := range cases {
		repaired, ok := allOffDurableDesiredReconciled(testCase.durable, testCase.desired)
		if ok != testCase.wantRepaired {
			t.Errorf("%s: reconciled = %v, want %v", testCase.name, ok, testCase.wantRepaired)
		}
		if testCase.wantRepaired && !persistedDesiredStatesEqual(repaired, testCase.desired) {
			t.Errorf("%s: repaired state = %+v, want the in-memory one %+v", testCase.name, repaired, testCase.desired)
		}
	}
}
