package control

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestStartupRecoveryOldInvocationClassification(t *testing.T) {
	tests := []struct {
		name      string
		service   leshyServiceIdentity
		jobType   string
		jobActive bool
		wantOldID string
		wantError bool
	}{
		{
			name:      "inactive without invocation waits for normal systemd start",
			service:   leshyServiceIdentity{ActiveState: "inactive"},
			wantOldID: "",
		},
		{
			name:      "failed without process waits for normal systemd start",
			service:   leshyServiceIdentity{ActiveState: "failed", InvocationID: "stale"},
			wantOldID: "",
		},
		{
			name:    "queued start without invocation waits passively",
			service: leshyServiceIdentity{ActiveState: "inactive"},
			jobType: "start", jobActive: true,
			wantOldID: "",
		},
		{
			name:    "already activating invocation is replaced",
			service: leshyServiceIdentity{ActiveState: "activating", InvocationID: "old-start"},
			jobType: "start", jobActive: true,
			wantOldID: "old-start",
		},
		{
			name:      "active invocation is replaced",
			service:   leshyServiceIdentity{ActiveState: "active", InvocationID: "old-active", MainPID: 20},
			wantOldID: "old-active",
		},
		{
			name:      "active invocation without identity fails closed",
			service:   leshyServiceIdentity{ActiveState: "active", MainPID: 20},
			wantError: true,
		},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			got, err := startupRecoveryOldInvocation(test.service, test.jobType, test.jobActive)
			if (err != nil) != test.wantError {
				t.Fatalf("classification error = %v, wantError %v", err, test.wantError)
			}
			if err == nil && got != test.wantOldID {
				t.Fatalf("old invocation = %q, want %q", got, test.wantOldID)
			}
		})
	}
}

func TestStartupRecoveryPermitIdentityCapturesFirstNormalStartJob(t *testing.T) {
	tests := []struct {
		name         string
		service      leshyServiceIdentity
		jobID        string
		jobType      string
		jobActive    bool
		wantOldID    string
		wantJobID    string
		wantPeerBind bool
		wantError    bool
	}{
		{
			name:    "waiting job captures its identity without consuming",
			service: leshyServiceIdentity{ActiveState: "failed", InvocationID: "previous"},
			jobID:   "42", jobType: "start",
			wantJobID: "42", wantPeerBind: true,
		},
		{
			name: "already running ExecStartPre invocation is not old",
			service: leshyServiceIdentity{
				InvocationID: "created-before-permit", ActiveState: "activating", ControlPID: 5151,
			},
			jobID: "42", jobType: "start", jobActive: true,
			wantJobID: "42", wantPeerBind: true,
		},
		{
			name:    "active previous process still needs replacement",
			service: leshyServiceIdentity{InvocationID: "previous", ActiveState: "active", MainPID: 77},
			jobID:   "42", jobType: "start", jobActive: true,
			wantOldID: "previous",
		},
		{
			name:    "inactive without a start job does not invent a job identity",
			service: leshyServiceIdentity{ActiveState: "inactive"},
		},
		{
			name:    "failed service with a live process fails closed",
			service: leshyServiceIdentity{ActiveState: "failed", MainPID: 77},
			jobID:   "42", jobType: "start",
			wantError: true,
		},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			oldID, jobID, bindOnPeer, err := startupRecoveryPermitIdentity(
				test.service, test.jobID, test.jobType, test.jobActive,
			)
			if (err != nil) != test.wantError {
				t.Fatalf("classification error = %v, wantError %v", err, test.wantError)
			}
			if err == nil && (oldID != test.wantOldID || jobID != test.wantJobID || bindOnPeer != test.wantPeerBind) {
				t.Fatalf("identity = (%q, %q, %t), want (%q, %q, %t)",
					oldID, jobID, bindOnPeer, test.wantOldID, test.wantJobID, test.wantPeerBind)
			}
		})
	}
}

func TestClaimStartupLeshyPeerBindsExactInvocationAndJob(t *testing.T) {
	permit := &leshyReloadPermit{
		startupRecovery:      true,
		bindInvocationOnPeer: true,
		expectedJobID:        "42",
	}
	claimed, err := claimStartupLeshyPeer(permit, "normal-start", "42")
	if err != nil || !claimed {
		t.Fatalf("claim authenticated normal start = (%t, %v), want (true, nil)", claimed, err)
	}
	if permit.expectedInvocationID != "normal-start" || permit.claimedInvocation != "normal-start" {
		t.Fatalf("permit invocation binding = (%q, %q), want normal-start", permit.expectedInvocationID, permit.claimedInvocation)
	}
	if claimed, err := claimStartupLeshyPeer(permit, "normal-start", "42"); err != nil || !claimed {
		t.Fatalf("same authenticated peer retry = (%t, %v), want (true, nil)", claimed, err)
	}
	for _, peer := range []struct{ invocation, job string }{
		{invocation: "normal-start", job: "43"},
		{invocation: "foreign-start", job: "42"},
		{invocation: "", job: "42"},
	} {
		if claimed, err := claimStartupLeshyPeer(permit, peer.invocation, peer.job); err != nil || claimed {
			t.Fatalf("accepted foreign peer (%q, %q): (%t, %v)", peer.invocation, peer.job, claimed, err)
		}
	}
}

type startupRecoverySequenceObserver struct {
	phase         int
	runningJobID  string
	lastJobActive bool
	consumed      bool
}

func (o *startupRecoverySequenceObserver) ReadServiceIdentity() (leshyServiceIdentity, error) {
	switch o.phase {
	case 0:
		return leshyServiceIdentity{ActiveState: "inactive"}, nil
	case 1:
		return leshyServiceIdentity{
			InvocationID: "created-before-permit", ActiveState: "activating", ControlPID: 5151,
		}, nil
	default:
		return leshyServiceIdentity{
			InvocationID: "created-before-permit", ActiveState: "active", Type: "exec", MainPID: 77,
		}, nil
	}
}

func (o *startupRecoverySequenceObserver) ReadUnitJob() (id, jobType string, active bool, err error) {
	switch o.phase {
	case 0:
		o.phase = 1
		o.lastJobActive = false
		return "42", "start", false, nil
	case 1:
		o.lastJobActive = true
		return o.runningJobID, "start", true, nil
	default:
		o.lastJobActive = false
		return "", "", false, nil
	}
}

func (*startupRecoverySequenceObserver) ReadProcessIdentity(int) (StartupLeshyProcessIdentity, error) {
	return StartupLeshyProcessIdentity{}, nil
}

func (o *startupRecoverySequenceObserver) ConsumeStartupPermit(
	peer StartupLeshyPeerIdentity,
	authorize func(invocationID, jobID string) (bool, error),
) error {
	if o.phase != 1 || !o.lastJobActive || peer.PID != 5151 || peer.InvocationID != "created-before-permit" || peer.JobID != "42" {
		return fmt.Errorf("permit was consumed before the captured running ExecStartPre peer")
	}
	allowed, err := authorize(peer.InvocationID, peer.JobID)
	if err != nil {
		return err
	}
	if !allowed {
		return fmt.Errorf("authenticated peer did not receive the startup permit")
	}
	o.consumed = true
	o.phase = 2
	return nil
}

func TestPlatformAwaitLeshyStartupRecoveryUsesCapturedWaitingJob(t *testing.T) {
	permit := &leshyReloadPermit{
		startupRecovery:      true,
		bindInvocationOnPeer: true,
		expectedJobID:        "42",
	}
	observer := &startupRecoverySequenceObserver{runningJobID: "42"}
	authorize := func(invocationID, jobID string) (bool, error) {
		return claimStartupLeshyPeer(permit, invocationID, jobID)
	}
	if err := platformAwaitLeshyStartupRecovery(context.Background(), permit, nil, observer, authorize); err != nil {
		t.Fatalf("await captured normal start: %v", err)
	}
	if !observer.consumed || permit.expectedInvocationID != "created-before-permit" || permit.claimedInvocation != "created-before-permit" {
		t.Fatalf("normal job permit was not consumed by its actual invocation: observer=%+v permit=(%q,%q)",
			observer, permit.expectedInvocationID, permit.claimedInvocation)
	}
}

func TestPlatformAwaitLeshyStartupRecoveryRejectsReplacedWaitingJob(t *testing.T) {
	permit := &leshyReloadPermit{
		startupRecovery:      true,
		bindInvocationOnPeer: true,
		expectedJobID:        "42",
	}
	observer := &startupRecoverySequenceObserver{runningJobID: "43"}
	authorize := func(invocationID, jobID string) (bool, error) {
		return claimStartupLeshyPeer(permit, invocationID, jobID)
	}
	if err := platformAwaitLeshyStartupRecovery(context.Background(), permit, nil, observer, authorize); err == nil {
		t.Fatal("accepted a replacement Leshy start job")
	}
	if observer.consumed || permit.claimedInvocation != "" {
		t.Fatalf("replaced job consumed the permit: observer=%+v claimed=%q", observer, permit.claimedInvocation)
	}
}

func TestValidateStartupLeshyPeerSystemdIdentity(t *testing.T) {
	command := []string{
		"/usr/local/bin/kikimora-core", "wait-leshy-startup",
		"--socket", DefaultLeshyStartupGateAddress, "--timeout", "45s",
	}
	basePeer := StartupLeshyPeerIdentity{
		PID: 5151, UID: 0, StartTimeTicks: 9876,
		Cgroup:  "0::/system.slice/leshy.service\n",
		Command: command, InvocationID: "current-invocation", JobID: "53",
	}
	baseService := leshyServiceIdentity{
		InvocationID: "current-invocation", ActiveState: "activating", ControlPID: 5151,
		Type: "exec", ControlGroup: "/system.slice/leshy.service",
		BinaryPath: "/usr/local/bin/leshy", ConfigPath: "/etc/kikimora/leshy/config.toml",
		ExecStartArgs:    []string{"/usr/local/bin/leshy", "/etc/kikimora/leshy/config.toml"},
		ExecStartPreArgs: command,
	}

	tests := []struct {
		name      string
		peer      StartupLeshyPeerIdentity
		service   leshyServiceIdentity
		jobID     string
		jobType   string
		jobActive bool
		wantError bool
	}{
		{name: "direct ExecStartPre consumes the current start job", peer: basePeer, service: baseService, jobID: "53", jobType: "start", jobActive: true},
		{name: "other root process in the same unit", peer: func() StartupLeshyPeerIdentity { p := basePeer; p.PID = 5152; return p }(), service: baseService, jobID: "53", jobType: "start", jobActive: true, wantError: true},
		{name: "stale invocation", peer: func() StartupLeshyPeerIdentity { p := basePeer; p.InvocationID = "old-invocation"; return p }(), service: baseService, jobID: "53", jobType: "start", jobActive: true, wantError: true},
		{name: "non-activating service", peer: basePeer, service: func() leshyServiceIdentity { s := baseService; s.ActiveState = "active"; return s }(), jobID: "53", jobType: "start", jobActive: true, wantError: true},
		{name: "different job", peer: basePeer, service: baseService, jobID: "54", jobType: "start", jobActive: true, wantError: true},
		{name: "restart job", peer: basePeer, service: baseService, jobID: "53", jobType: "restart", jobActive: true, wantError: true},
		{name: "missing start job", peer: basePeer, service: baseService, jobID: "", jobType: "", jobActive: false, wantError: true},
		{name: "simple service type", peer: basePeer, service: func() leshyServiceIdentity { s := baseService; s.Type = "simple"; return s }(), jobID: "53", jobType: "start", jobActive: true, wantError: true},
		{name: "wrapped ExecStart", peer: basePeer, service: func() leshyServiceIdentity {
			s := baseService
			s.ExecStartArgs = []string{"/bin/sh", "-c", "exec /usr/local/bin/leshy /etc/kikimora/leshy/config.toml"}
			return s
		}(), jobID: "53", jobType: "start", jobActive: true, wantError: true},
		{name: "mismatched service control group", peer: basePeer, service: func() leshyServiceIdentity {
			s := baseService
			s.ControlGroup = "/system.slice/other.service"
			return s
		}(), jobID: "53", jobType: "start", jobActive: true, wantError: true},
		{name: "wrapped ExecStartPre", peer: func() StartupLeshyPeerIdentity {
			p := basePeer
			p.Command = []string{"/bin/sh", "-c", "kikimora-core wait-leshy-startup"}
			return p
		}(), service: baseService, jobID: "53", jobType: "start", jobActive: true, wantError: true},
		{name: "unstable peer identity", peer: func() StartupLeshyPeerIdentity { p := basePeer; p.StartTimeTicks = 0; return p }(), service: baseService, jobID: "53", jobType: "start", jobActive: true, wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateStartupLeshyPeerSystemdIdentity(test.peer, test.service, test.jobID, test.jobType, test.jobActive)
			if (err != nil) != test.wantError {
				t.Fatalf("validation error = %v, wantError %v", err, test.wantError)
			}
		})
	}
}

func TestValidateStartupLeshyProcessIdentityUsesSystemdExecAndCgroup(t *testing.T) {
	service := leshyServiceIdentity{
		InvocationID: "current-invocation", ActiveState: "active", Type: "exec", MainPID: 42,
		ControlGroup: "/system.slice/leshy.service",
		BinaryPath:   "/usr/local/bin/leshy", ConfigPath: "/etc/kikimora/leshy/config.toml",
		ExecStartArgs: []string{"/usr/local/bin/leshy", "/etc/kikimora/leshy/config.toml"},
	}
	process := StartupLeshyProcessIdentity{
		PID: 42, StartTimeTicks: 9876, Cgroup: "0::/system.slice/leshy.service\n",
	}
	if err := validateStartupLeshyProcessIdentity(process, service); err != nil {
		t.Fatalf("systemd process identity should validate without proc executable access: %v", err)
	}
	process.StartTimeTicks = 0
	if err := validateStartupLeshyProcessIdentity(process, service); err == nil {
		t.Fatal("accepted process identity without a stable lifetime")
	}
}

func TestPlatformReadStartupFileIdentity(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "leshy-config.toml")
	if err := os.WriteFile(path, []byte("zone direct {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := platformReadStartupFileIdentity(path, false)
	if err != nil {
		t.Fatalf("identify startup config: %v", err)
	}
	if first.Size == 0 || first.Inode == 0 || first.SHA256 == ([sha256.Size]byte{}) {
		t.Fatalf("incomplete startup file identity: %+v", first)
	}
	if err := os.WriteFile(path, []byte("zone changed {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := platformReadStartupFileIdentity(path, false)
	if err != nil {
		t.Fatalf("re-identify startup config: %v", err)
	}
	if second == first {
		t.Fatal("accepted changed startup file identity")
	}
	link := filepath.Join(root, "config-link.toml")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := platformReadStartupFileIdentity(link, false); err == nil {
		t.Fatal("accepted a symlink as a startup file")
	}
}

func TestParseStartupPeerProcessStartTime(t *testing.T) {
	fields := make([]string, 20)
	for i := range fields {
		fields[i] = "0"
	}
	fields[0] = "S"
	fields[19] = "9876"
	stat := "42 (worker ) with parens) " + strings.Join(fields, " ")

	got, err := parseStartupPeerProcessStartTime(stat)
	if err != nil {
		t.Fatalf("parse proc stat: %v", err)
	}
	if got != 9876 {
		t.Fatalf("start time = %d, want 9876", got)
	}
	if _, err := parseStartupPeerProcessStartTime("malformed"); err == nil {
		t.Fatal("accepted malformed proc stat")
	}
}

func TestParseLeshyUnitJob(t *testing.T) {
	tests := []struct {
		name       string
		output     string
		wantID     string
		wantType   string
		wantActive bool
	}{
		{
			name:       "running Leshy start job",
			output:     "JOB   UNIT                       TYPE  STATE\n13188 leshy.service              start running\n",
			wantID:     "13188",
			wantType:   "start",
			wantActive: true,
		},
		{
			name:       "waiting Leshy start job",
			output:     "13188 leshy.service              start waiting\n",
			wantID:     "13188",
			wantType:   "start",
			wantActive: false,
		},
		{
			name:   "no Leshy job",
			output: "13195 kikimora-leshy-dns.service start waiting\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			id, jobType, active, err := parseLeshyUnitJob(test.output)
			if err != nil {
				t.Fatalf("parse Leshy job: %v", err)
			}
			if id != test.wantID || jobType != test.wantType || active != test.wantActive {
				t.Fatalf("job = (%q, %q, %v), want (%q, %q, %v)", id, jobType, active, test.wantID, test.wantType, test.wantActive)
			}
		})
	}
}

func TestAuthorizeLeshyStartupTracesTransientDenialsWithoutChangingGateResponse(t *testing.T) {
	cases := []struct {
		name         string
		permit       *leshyReloadPermit
		invocationID string
		jobID        string
		wantReason   string
	}{
		{
			name:         "permit absent",
			invocationID: "invocation-a",
			jobID:        "job-a",
			wantReason:   "reason=permit-absent",
		},
		{
			name: "invocation missing",
			permit: &leshyReloadPermit{
				kind: leshyReloadPermitStartupAllOff, attemptID: "attempt-missing-invocation",
				oldInvocationID: "old", startupRecovery: true, expectedJobID: "job-a", bindInvocationOnPeer: true,
			},
			jobID:      "job-a",
			wantReason: "reason=invocation-missing-or-stale",
		},
		{
			name: "old invocation",
			permit: &leshyReloadPermit{
				kind: leshyReloadPermitStartupAllOff, attemptID: "attempt-old-invocation",
				oldInvocationID: "old", startupRecovery: true, expectedJobID: "job-a", bindInvocationOnPeer: true,
			},
			invocationID: "old", jobID: "job-a",
			wantReason: "reason=invocation-missing-or-stale",
		},
		{
			name: "job mismatch",
			permit: &leshyReloadPermit{
				kind: leshyReloadPermitStartupAllOff, attemptID: "attempt-job-mismatch",
				oldInvocationID: "old", startupRecovery: true, expectedJobID: "expected-job", bindInvocationOnPeer: true,
			},
			invocationID: "new", jobID: "other-job",
			wantReason: "reason=recovery-job-mismatch",
		},
		{
			name: "invocation mismatch",
			permit: &leshyReloadPermit{
				kind: leshyReloadPermitStartupAllOff, attemptID: "attempt-invocation-mismatch",
				oldInvocationID: "old", startupRecovery: true, expectedJobID: "job-a",
				expectedInvocationID: "expected-invocation", bindInvocationOnPeer: true,
			},
			invocationID: "other-invocation", jobID: "job-a",
			wantReason: "reason=recovery-invocation-mismatch",
		},
		{
			name: "recovery binding unavailable",
			permit: &leshyReloadPermit{
				kind: leshyReloadPermitStartupAllOff, attemptID: "attempt-no-binding",
				oldInvocationID: "old", startupRecovery: true, expectedJobID: "job-a",
			},
			invocationID: "new", jobID: "job-a",
			wantReason: "reason=recovery-binding-unavailable",
		},
	}

	log := captureLeshyStartupGateDebugLog(t, func() {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				manager, err := NewManager(nil, &fakeLauncher{}, "")
				if err != nil {
					t.Fatal(err)
				}
				if tc.permit != nil {
					tc.permit.expiresAt = time.Now().Add(time.Minute)
					manager.leshyReloadPermit = tc.permit
				}
				ready, err := manager.authorizeLeshyStartup(tc.invocationID, tc.jobID)
				if err != nil || ready {
					t.Fatalf("transient denial changed gate result: ready=%t err=%v", ready, err)
				}
				response := leshyStartupGateResponse{Ready: ready}
				if err != nil {
					response.Error = err.Error()
				}
				if response.Ready || response.Error != "" {
					t.Fatalf("transient denial changed Ready/Error contract: %+v", response)
				}
				if tc.permit != nil && tc.permit.claimedInvocation != "" {
					t.Fatalf("transient denial consumed permit for invocation %q", tc.permit.claimedInvocation)
				}
			})
		}
	})

	for _, tc := range cases {
		if !strings.Contains(log, tc.wantReason) {
			t.Errorf("trace missing %q", tc.wantReason)
		}
	}
	for _, identifier := range []string{"attempt-job-mismatch", "expected-job", "other-job", "expected-invocation", "other-invocation"} {
		if strings.Contains(log, identifier) {
			t.Errorf("trace leaked identifier %q", identifier)
		}
	}
}

func TestAuthorizeLeshyStartupTraceDeduplicatesByAttemptAndReason(t *testing.T) {
	log := captureLeshyStartupGateDebugLog(t, func() {
		manager, err := NewManager(nil, &fakeLauncher{}, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, attemptID := range []string{"attempt-a", "attempt-a", "attempt-b"} {
			manager.leshyReloadPermit = &leshyReloadPermit{
				kind: leshyReloadPermitStartupAllOff, attemptID: attemptID,
				oldInvocationID: "old", startupRecovery: true, expectedJobID: "expected-job", bindInvocationOnPeer: true,
				expiresAt: time.Now().Add(time.Minute),
			}
			ready, err := manager.authorizeLeshyStartup("new", "other-job")
			if err != nil || ready {
				t.Fatalf("transient denial changed gate result: ready=%t err=%v", ready, err)
			}
		}
	})
	if got := strings.Count(log, "reason=recovery-job-mismatch"); got != 2 {
		t.Fatalf("same denial should log once per permit attempt, got %d lines: %s", got, log)
	}
	if strings.Contains(log, "attempt-a") || strings.Contains(log, "attempt-b") || strings.Contains(log, "expected-job") || strings.Contains(log, "other-job") {
		t.Fatalf("trace leaked systemd or permit identifiers: %s", log)
	}
}

func TestLeshyStartupGateTraceIsOptIn(t *testing.T) {
	log := captureLeshyStartupGateDebugLogWithEnabled(t, false, func() {
		manager, err := NewManager(nil, &fakeLauncher{}, "")
		if err != nil {
			t.Fatal(err)
		}
		manager.traceLeshyStartupGate("attempt-a", "ready=false reason=recovery-job-mismatch")
	})
	if log != "" {
		t.Fatalf("disabled startup-gate trace wrote output: %s", log)
	}
}

func TestStartupLeshyPeerDenialReasonClassifiesTransientRejections(t *testing.T) {
	permit := &leshyReloadPermit{startupRecovery: true, oldInvocationID: "old", expectedJobID: "job-a", bindInvocationOnPeer: true}
	tests := []struct {
		name         string
		permit       *leshyReloadPermit
		invocationID string
		jobID        string
		want         string
	}{
		{name: "missing permit", invocationID: "new", jobID: "job-a", want: "recovery-permit-unavailable"},
		{name: "missing invocation", permit: permit, jobID: "job-a", want: "invocation-missing-or-stale"},
		{name: "old invocation", permit: permit, invocationID: "old", jobID: "job-a", want: "invocation-missing-or-stale"},
		{name: "wrong job", permit: permit, invocationID: "new", jobID: "other", want: "recovery-job-mismatch"},
		{
			name: "unbound invocation", permit: &leshyReloadPermit{startupRecovery: true, oldInvocationID: "old", expectedJobID: "job-a"},
			invocationID: "new", jobID: "job-a", want: "recovery-binding-unavailable",
		},
		{
			name: "wrong invocation", permit: &leshyReloadPermit{startupRecovery: true, oldInvocationID: "old", expectedJobID: "job-a", expectedInvocationID: "expected", bindInvocationOnPeer: true},
			invocationID: "new", jobID: "job-a", want: "recovery-invocation-mismatch",
		},
		{name: "accepted peer", permit: permit, invocationID: "new", jobID: "job-a", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := startupLeshyPeerDenialReason(tc.permit, tc.invocationID, tc.jobID); got != tc.want {
				t.Fatalf("denial reason = %q, want %q", got, tc.want)
			}
		})
	}
}

func captureLeshyStartupGateDebugLog(t *testing.T, run func()) string {
	return captureLeshyStartupGateDebugLogWithEnabled(t, true, run)
}

func captureLeshyStartupGateDebugLogWithEnabled(t *testing.T, enabled bool, run func()) string {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "leshy-startup-gate-*.log")
	if err != nil {
		t.Fatal(err)
	}
	debugMu.Lock()
	oldFile, oldOn, oldInit := debugFile, debugOn, debugInit
	debugFile, debugOn, debugInit = file, enabled, true
	debugMu.Unlock()
	t.Cleanup(func() {
		debugMu.Lock()
		debugFile, debugOn, debugInit = oldFile, oldOn, oldInit
		debugMu.Unlock()
		_ = file.Close()
	})

	run()
	if err := file.Sync(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestEvaluateCoreStartupBarrierRequiresStrictProofOrScopedPermit(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	validPermit := func() *leshyReloadPermit {
		return &leshyReloadPermit{
			kind: leshyReloadPermitStartupAllOff, attemptID: "attempt-1",
			startupRecovery: true, expectedJobID: "53", bindInvocationOnPeer: true,
			expiresAt: now.Add(time.Minute),
		}
	}

	t.Run("strict managed route proof", func(t *testing.T) {
		ready, err := evaluateCoreStartupBarrier(Snapshot{
			StartupReady: true, ModeTransition: "none", ManagedMode: true, RouteAuthorityReady: true,
		}, nil, now, "", "", nil)
		if err != nil || !ready {
			t.Fatalf("strict startup proof = (%t, %v), want (true, nil)", ready, err)
		}
	})

	t.Run("local startup retains existing predicate", func(t *testing.T) {
		ready, err := evaluateCoreStartupBarrier(Snapshot{
			StartupReady: true, ModeTransition: "none", ManagedMode: false,
		}, nil, now, "", "", nil)
		if err != nil || !ready {
			t.Fatalf("local startup proof = (%t, %v), want (true, nil)", ready, err)
		}
	})

	t.Run("composition alone and absent permit remain closed", func(t *testing.T) {
		ready, err := evaluateCoreStartupBarrier(Snapshot{
			CompositionTransition: CompositionTransitionSnapshot{Active: true},
			ManagedMode:           true,
		}, nil, now, "", "", nil)
		if err != nil || ready {
			t.Fatalf("composition-only startup = (%t, %v), want (false, nil)", ready, err)
		}
	})

	t.Run("scoped permit waits for exact current Leshy start job", func(t *testing.T) {
		for _, job := range []struct{ id, kind string }{{"", ""}, {"54", "start"}, {"53", "restart"}} {
			ready, err := evaluateCoreStartupBarrier(Snapshot{ManagedMode: true}, validPermit(), now, job.id, job.kind, func(*leshyReloadPermit) error {
				t.Fatalf("permit validator ran for mismatched job (%q, %q)", job.id, job.kind)
				return nil
			})
			if err != nil || ready {
				t.Fatalf("mismatched Leshy job (%q, %q) = (%t, %v), want (false, nil)", job.id, job.kind, ready, err)
			}
		}
	})

	t.Run("prepared scoped permit is validated but not consumed", func(t *testing.T) {
		permit := validPermit()
		ready, err := evaluateCoreStartupBarrier(Snapshot{ManagedMode: true}, permit, now, "53", "start", func(candidate *leshyReloadPermit) error {
			if candidate == permit {
				t.Fatal("validator received the live permit instead of a copy")
			}
			if candidate.kind != leshyReloadPermitStartupAllOff || !candidate.startupRecovery || candidate.expectedJobID != "53" {
				t.Fatalf("validator received the wrong permit: %+v", candidate)
			}
			candidate.claimedInvocation = "test-mutation"
			return nil
		})
		if err != nil || !ready {
			t.Fatalf("validated scoped permit = (%t, %v), want (true, nil)", ready, err)
		}
		if permit.claimedInvocation != "" || permit.expectedInvocationID != "" {
			t.Fatalf("barrier consumed or bound live permit: %+v", permit)
		}
	})

	t.Run("expired permit stays closed", func(t *testing.T) {
		permit := validPermit()
		permit.expiresAt = now
		ready, err := evaluateCoreStartupBarrier(Snapshot{ManagedMode: true}, permit, now, "53", "start", func(*leshyReloadPermit) error {
			t.Fatal("expired permit reached validator")
			return nil
		})
		if err != nil || ready {
			t.Fatalf("expired permit = (%t, %v), want (false, nil)", ready, err)
		}
	})

	t.Run("unscoped or unbound permit stays closed", func(t *testing.T) {
		permit := validPermit()
		permit.startupRecovery = false
		ready, err := evaluateCoreStartupBarrier(Snapshot{ManagedMode: true}, permit, now, "53", "start", nil)
		if err != nil || ready {
			t.Fatalf("non-recovery permit = (%t, %v), want (false, nil)", ready, err)
		}
		permit = validPermit()
		permit.expectedJobID = ""
		ready, err = evaluateCoreStartupBarrier(Snapshot{ManagedMode: true}, permit, now, "53", "start", nil)
		if err != nil || ready {
			t.Fatalf("unbound permit = (%t, %v), want (false, nil)", ready, err)
		}
	})

	t.Run("invalid permit validation fails closed", func(t *testing.T) {
		ready, err := evaluateCoreStartupBarrier(Snapshot{ManagedMode: true}, validPermit(), now, "53", "start", func(*leshyReloadPermit) error {
			return fmt.Errorf("stale journal")
		})
		if ready || err == nil {
			t.Fatalf("invalid scoped permit = (%t, %v), want (false, error)", ready, err)
		}
	})
}

func TestCoreStartupBarrierRechecksJobAndPermitAfterValidation(t *testing.T) {
	if !sameCoreStartupBarrierJob("53", "53", "start", false, "53", "start", true) {
		t.Fatal("same waiting-to-running start job was rejected")
	}
	if sameCoreStartupBarrierJob("53", "53", "start", false, "54", "start", true) {
		t.Fatal("replacement start job was accepted")
	}
	if sameCoreStartupBarrierJob("53", "53", "start", false, "53", "restart", true) {
		t.Fatal("changed job type was accepted")
	}

	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	approved := &leshyReloadPermit{
		kind: leshyReloadPermitStartupAllOff, attemptID: "attempt-1",
		startupRecovery: true, expectedJobID: "53", bindInvocationOnPeer: true,
		expiresAt: now.Add(time.Minute),
	}
	current := *approved
	if !coreStartupBarrierPermitStillCurrent(&current, approved, now) {
		t.Fatal("unchanged current permit was rejected")
	}
	current.expectedJobID = "54"
	if coreStartupBarrierPermitStillCurrent(&current, approved, now) {
		t.Fatal("replacement permit was accepted")
	}
	current = *approved
	current.claimedInvocation = "already-consumed"
	if coreStartupBarrierPermitStillCurrent(&current, approved, now) {
		t.Fatal("consumed permit was accepted")
	}
}

func TestValidateCoreStartupBarrierPeerSystemdIdentity(t *testing.T) {
	barrierCommand := []string{"/usr/local/bin/kikimora-core", "wait-startup-barrier", "--timeout=75s"}
	basePeer := coreStartupBarrierPeer{
		PID: 5151, UID: 0, StartTimeTicks: 9876,
		Cgroup:  "0::/system.slice/kikimora-core.service\n",
		Command: barrierCommand, InvocationID: "current-invocation", JobID: "53",
	}
	baseService := coreStartupBarrierServiceIdentity{
		InvocationID: "current-invocation", ActiveState: "activating", Type: "simple",
		ControlPID: 5151, ControlGroup: "/system.slice/kikimora-core.service",
		ExecStartPostArgs: [][]string{
			{"/usr/libexec/kikimora/kikimora-authorize-user", "--apply-runtime-acl", "--wait-ms", "10000"},
			barrierCommand,
		},
	}
	tests := []struct {
		name      string
		peer      coreStartupBarrierPeer
		service   coreStartupBarrierServiceIdentity
		jobID     string
		jobType   string
		jobActive bool
		wantError bool
	}{
		{name: "exact current ExecStartPost peer", peer: basePeer, service: baseService, jobID: "53", jobType: "start", jobActive: true},
		{name: "foreign uid", peer: func() coreStartupBarrierPeer { p := basePeer; p.UID = 1000; return p }(), service: baseService, jobID: "53", jobType: "start", jobActive: true, wantError: true},
		{name: "different ControlPID", peer: func() coreStartupBarrierPeer { p := basePeer; p.PID = 5152; return p }(), service: baseService, jobID: "53", jobType: "start", jobActive: true, wantError: true},
		{name: "stale invocation", peer: func() coreStartupBarrierPeer { p := basePeer; p.InvocationID = "old"; return p }(), service: baseService, jobID: "53", jobType: "start", jobActive: true, wantError: true},
		{name: "replaced job", peer: basePeer, service: baseService, jobID: "54", jobType: "start", jobActive: true, wantError: true},
		{name: "wrong job type", peer: basePeer, service: baseService, jobID: "53", jobType: "restart", jobActive: true, wantError: true},
		{name: "non-running job", peer: basePeer, service: baseService, jobID: "53", jobType: "start", jobActive: false, wantError: true},
		{name: "foreign cgroup", peer: func() coreStartupBarrierPeer { p := basePeer; p.Cgroup = "0::/system.slice/other.service\n"; return p }(), service: baseService, jobID: "53", jobType: "start", jobActive: true, wantError: true},
		{name: "not activating", peer: basePeer, service: func() coreStartupBarrierServiceIdentity { s := baseService; s.ActiveState = "active"; return s }(), jobID: "53", jobType: "start", jobActive: true, wantError: true},
		{name: "wrong packaged command", peer: func() coreStartupBarrierPeer {
			p := basePeer
			p.Command = []string{"/bin/sh", "-c", "kikimora-core wait-startup-barrier"}
			return p
		}(), service: baseService, jobID: "53", jobType: "start", jobActive: true, wantError: true},
		{name: "loaded unit has no barrier command", peer: basePeer, service: func() coreStartupBarrierServiceIdentity {
			s := baseService
			s.ExecStartPostArgs = s.ExecStartPostArgs[:1]
			return s
		}(), jobID: "53", jobType: "start", jobActive: true, wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateCoreStartupBarrierPeerSystemdIdentity(test.peer, test.service, test.jobID, test.jobType, test.jobActive)
			if (err != nil) != test.wantError {
				t.Fatalf("validation error = %v, wantError %v", err, test.wantError)
			}
		})
	}
}

func TestParseSystemdExecCommands(t *testing.T) {
	output := "{ path=/usr/libexec/kikimora/kikimora-authorize-user ; argv[]=/usr/libexec/kikimora/kikimora-authorize-user --apply-runtime-acl --wait-ms 10000 ; ignore_errors=no ; } { path=/usr/local/bin/kikimora-core ; argv[]=/usr/local/bin/kikimora-core wait-startup-barrier --timeout=75s ; ignore_errors=no ; }"
	got, err := parseSystemdExecCommands("ExecStartPost", output)
	if err != nil {
		t.Fatalf("parse ExecStartPost: %v", err)
	}
	want := [][]string{
		{"/usr/libexec/kikimora/kikimora-authorize-user", "--apply-runtime-acl", "--wait-ms", "10000"},
		{"/usr/local/bin/kikimora-core", "wait-startup-barrier", "--timeout=75s"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("commands = %#v, want %#v", got, want)
	}
}

func TestParseSystemdUnitJob(t *testing.T) {
	output := "13188 leshy.service start waiting\n13189 kikimora-core.service start running\n"
	id, jobType, active, err := parseSystemdUnitJob(output, "kikimora-core.service")
	if err != nil || id != "13189" || jobType != "start" || !active {
		t.Fatalf("Core job = (%q, %q, %t, %v), want (13189, start, true, nil)", id, jobType, active, err)
	}
	id, jobType, active, err = parseSystemdUnitJob(output, "kikimora-core.service.replaced")
	if err != nil || id != "" || jobType != "" || active {
		t.Fatalf("replaced Core job = (%q, %q, %t, %v), want empty, nil", id, jobType, active, err)
	}
}
