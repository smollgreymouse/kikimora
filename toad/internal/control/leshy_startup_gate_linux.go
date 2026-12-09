//go:build linux

package control

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type leshyStartupGateRequest struct {
	Version int    `json:"version"`
	Purpose string `json:"purpose,omitempty"`
}

type coreStartupBarrierPeer struct {
	PID            int
	UID            uint32
	StartTimeTicks uint64
	Cgroup         string
	Command        []string
	InvocationID   string
	JobID          string
}

type coreStartupBarrierServiceIdentity struct {
	InvocationID      string
	ActiveState       string
	Type              string
	ControlPID        int
	ControlGroup      string
	ExecStartPostArgs [][]string
}

func startLeshyStartupGate(ctx context.Context, socket string, manager *Manager) (<-chan error, error) {
	if socket == "" {
		socket = DefaultLeshyStartupGateAddress
	}
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		return nil, fmt.Errorf("create the Leshy startup gate directory: %w", err)
	}
	if info, err := os.Lstat(socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("refuse to replace non-socket Leshy startup gate path %s", socket)
		}
		if err := os.Remove(socket); err != nil {
			return nil, fmt.Errorf("remove stale Leshy startup gate socket: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect Leshy startup gate path: %w", err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("listen on Leshy startup gate: %w", err)
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		_ = os.Remove(socket)
		return nil, fmt.Errorf("protect Leshy startup gate socket: %w", err)
	}
	done := make(chan error, 1)
	go func() {
		defer close(done)
		defer os.Remove(socket)
		go func() {
			<-ctx.Done()
			_ = listener.Close()
		}()
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
					done <- nil
					return
				}
				if ne, ok := err.(net.Error); ok && ne.Temporary() {
					time.Sleep(10 * time.Millisecond)
					continue
				}
				done <- fmt.Errorf("accept Leshy startup gate connection: %w", err)
				return
			}
			serveLeshyStartupGateConnection(conn, manager)
		}
	}()
	return done, nil
}

func serveLeshyStartupGateConnection(conn *net.UnixConn, manager *Manager) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	var request leshyStartupGateRequest
	if err := json.NewDecoder(conn).Decode(&request); err != nil || request.Version != 1 {
		_ = json.NewEncoder(conn).Encode(leshyStartupGateResponse{Error: "invalid Leshy startup gate request"})
		return
	}
	var ready bool
	var err error
	switch request.Purpose {
	case "":
		peer, err := leshyStartupPeerInvocation(conn)
		if err != nil {
			_ = json.NewEncoder(conn).Encode(leshyStartupGateResponse{Error: err.Error()})
			return
		}
		ready, err = manager.authorizeLeshyStartup(peer.InvocationID, peer.JobID)
	case coreStartupBarrierPurpose:
		if _, err := coreStartupBarrierPeerInvocation(conn); err != nil {
			_ = json.NewEncoder(conn).Encode(leshyStartupGateResponse{Error: err.Error()})
			return
		}
		ready, err = manager.coreStartupBarrierReady()
	default:
		_ = json.NewEncoder(conn).Encode(leshyStartupGateResponse{Error: "unknown startup gate purpose"})
		return
	}
	response := leshyStartupGateResponse{Ready: ready}
	if err != nil {
		response.Error = err.Error()
	}
	_ = json.NewEncoder(conn).Encode(response)
}

func leshyStartupPeerInvocation(conn *net.UnixConn) (StartupLeshyPeerIdentity, error) {
	var pid int
	var uid uint32
	raw, err := conn.SyscallConn()
	if err != nil {
		return StartupLeshyPeerIdentity{}, fmt.Errorf("inspect Leshy startup gate peer: %w", err)
	}
	var controlErr error
	if err := raw.Control(func(fd uintptr) {
		credential, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		if err != nil {
			controlErr = err
			return
		}
		pid, uid = int(credential.Pid), credential.Uid
	}); err != nil {
		return StartupLeshyPeerIdentity{}, err
	}
	if controlErr != nil {
		return StartupLeshyPeerIdentity{}, controlErr
	}
	peer := StartupLeshyPeerIdentity{PID: pid, UID: uid}
	startTime, err := startupPeerProcessStartTime(pid)
	if err != nil {
		return StartupLeshyPeerIdentity{}, err
	}
	cgroup, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return StartupLeshyPeerIdentity{}, fmt.Errorf("read Leshy startup peer cgroup: %w", err)
	}
	peer.Cgroup = string(cgroup)
	argsData, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return StartupLeshyPeerIdentity{}, fmt.Errorf("read Leshy startup peer command: %w", err)
	}
	args := strings.Split(strings.TrimRight(string(argsData), "\x00"), "\x00")
	peer.Command = args
	service, err := readLeshyServiceIdentity()
	if err != nil {
		return StartupLeshyPeerIdentity{}, fmt.Errorf("verify the current Leshy systemd invocation: %w", err)
	}
	jobID, jobType, jobActive, err := leshyUnitJob()
	if err != nil {
		return StartupLeshyPeerIdentity{}, fmt.Errorf("verify the Leshy systemd start job: %w", err)
	}
	peer.StartTimeTicks = startTime
	peer.InvocationID = service.InvocationID
	peer.JobID = jobID
	if err := validateStartupLeshyPeerSystemdIdentity(peer, service, jobID, jobType, jobActive); err != nil {
		return StartupLeshyPeerIdentity{}, err
	}
	startTimeAfter, err := startupPeerProcessStartTime(pid)
	if err != nil {
		return StartupLeshyPeerIdentity{}, err
	}
	serviceAfter, err := readLeshyServiceIdentity()
	if err != nil {
		return StartupLeshyPeerIdentity{}, fmt.Errorf("recheck the Leshy systemd invocation: %w", err)
	}
	jobIDAfter, jobTypeAfter, jobActiveAfter, err := leshyUnitJob()
	if err != nil {
		return StartupLeshyPeerIdentity{}, fmt.Errorf("recheck the Leshy systemd start job: %w", err)
	}
	if startTimeAfter != startTime || !sameStartupLeshyServiceIdentity(service, serviceAfter) ||
		jobIDAfter != jobID || jobTypeAfter != jobType || jobActiveAfter != jobActive {
		return StartupLeshyPeerIdentity{}, fmt.Errorf("Leshy startup peer or systemd start attempt changed during identity validation")
	}
	if err := validateStartupLeshyPeerSystemdIdentity(peer, serviceAfter, jobIDAfter, jobTypeAfter, jobActiveAfter); err != nil {
		return StartupLeshyPeerIdentity{}, err
	}
	return peer, nil
}

func validateStartupLeshyPeerSystemdIdentity(
	peer StartupLeshyPeerIdentity,
	service leshyServiceIdentity,
	jobID, jobType string,
	jobActive bool,
) error {
	if err := ValidateStartupLeshyPeerIdentity(peer); err != nil {
		return err
	}
	if service.ActiveState != "activating" || service.ControlPID != peer.PID {
		return fmt.Errorf("Leshy startup peer is not the active ExecStartPre control process")
	}
	if service.ControlGroup == "" || !processBelongsToCgroup(peer.Cgroup, service.ControlGroup) {
		return fmt.Errorf("Leshy startup peer is not in the current systemd control group")
	}
	if err := validateStartupLeshyExecStart(service, nil); err != nil {
		return err
	}
	if service.InvocationID == "" || peer.InvocationID != service.InvocationID {
		return fmt.Errorf("Leshy startup peer invocation does not match the current systemd unit")
	}
	if !jobActive || jobType != "start" || jobID == "" || peer.JobID != jobID {
		return fmt.Errorf("Leshy startup peer is not attached to the current systemd start job")
	}
	if len(service.ExecStartPreArgs) == 0 || !sameStartupCommand(peer.Command, service.ExecStartPreArgs) {
		return fmt.Errorf("Leshy startup peer does not match the configured ExecStartPre command")
	}
	return nil
}

func coreStartupBarrierPeerInvocation(conn *net.UnixConn) (coreStartupBarrierPeer, error) {
	var pid int
	var uid uint32
	raw, err := conn.SyscallConn()
	if err != nil {
		return coreStartupBarrierPeer{}, fmt.Errorf("inspect Core startup barrier peer: %w", err)
	}
	var controlErr error
	if err := raw.Control(func(fd uintptr) {
		credential, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		if err != nil {
			controlErr = err
			return
		}
		pid, uid = int(credential.Pid), credential.Uid
	}); err != nil {
		return coreStartupBarrierPeer{}, err
	}
	if controlErr != nil {
		return coreStartupBarrierPeer{}, controlErr
	}
	peer := coreStartupBarrierPeer{PID: pid, UID: uid}
	startTime, err := startupPeerProcessStartTime(pid)
	if err != nil {
		return coreStartupBarrierPeer{}, fmt.Errorf("read Core startup barrier peer lifetime: %w", err)
	}
	cgroup, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return coreStartupBarrierPeer{}, fmt.Errorf("read Core startup barrier peer cgroup: %w", err)
	}
	peer.Cgroup = string(cgroup)
	argsData, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return coreStartupBarrierPeer{}, fmt.Errorf("read Core startup barrier peer command: %w", err)
	}
	peer.Command = strings.Split(strings.TrimRight(string(argsData), "\x00"), "\x00")
	service, err := readCoreStartupBarrierServiceIdentity()
	if err != nil {
		return coreStartupBarrierPeer{}, fmt.Errorf("verify the current Core systemd invocation: %w", err)
	}
	jobID, jobType, jobActive, err := coreUnitJob()
	if err != nil {
		return coreStartupBarrierPeer{}, fmt.Errorf("verify the Core systemd start job: %w", err)
	}
	peer.StartTimeTicks = startTime
	peer.InvocationID = service.InvocationID
	peer.JobID = jobID
	if err := validateCoreStartupBarrierPeerSystemdIdentity(peer, service, jobID, jobType, jobActive); err != nil {
		return coreStartupBarrierPeer{}, err
	}
	startTimeAfter, err := startupPeerProcessStartTime(pid)
	if err != nil {
		return coreStartupBarrierPeer{}, fmt.Errorf("recheck Core startup barrier peer lifetime: %w", err)
	}
	serviceAfter, err := readCoreStartupBarrierServiceIdentity()
	if err != nil {
		return coreStartupBarrierPeer{}, fmt.Errorf("recheck the Core systemd invocation: %w", err)
	}
	jobIDAfter, jobTypeAfter, jobActiveAfter, err := coreUnitJob()
	if err != nil {
		return coreStartupBarrierPeer{}, fmt.Errorf("recheck the Core systemd start job: %w", err)
	}
	if startTimeAfter != startTime || !reflect.DeepEqual(service, serviceAfter) ||
		jobIDAfter != jobID || jobTypeAfter != jobType || jobActiveAfter != jobActive {
		return coreStartupBarrierPeer{}, fmt.Errorf("Core startup barrier peer or systemd start attempt changed during identity validation")
	}
	if err := validateCoreStartupBarrierPeerSystemdIdentity(peer, serviceAfter, jobIDAfter, jobTypeAfter, jobActiveAfter); err != nil {
		return coreStartupBarrierPeer{}, err
	}
	return peer, nil
}

func validateCoreStartupBarrierPeerSystemdIdentity(
	peer coreStartupBarrierPeer,
	service coreStartupBarrierServiceIdentity,
	jobID, jobType string,
	jobActive bool,
) error {
	if peer.PID <= 0 || peer.UID != 0 || peer.StartTimeTicks == 0 {
		return fmt.Errorf("Core startup barrier requires a stable root-owned service peer")
	}
	if service.ActiveState != "activating" || service.ControlPID != peer.PID || service.Type != "simple" {
		return fmt.Errorf("Core startup barrier peer is not the active ExecStartPost control process")
	}
	if service.ControlGroup == "" || !processBelongsToCgroup(peer.Cgroup, service.ControlGroup) {
		return fmt.Errorf("Core startup barrier peer is not in the current systemd control group")
	}
	if service.InvocationID == "" || peer.InvocationID != service.InvocationID {
		return fmt.Errorf("Core startup barrier peer invocation does not match the current systemd unit")
	}
	if !jobActive || jobType != "start" || jobID == "" || peer.JobID != jobID {
		return fmt.Errorf("Core startup barrier peer is not attached to the current systemd start job")
	}
	if !isCoreStartupBarrierExecStartPost(peer.Command) {
		return fmt.Errorf("Core startup barrier peer is not the packaged barrier command")
	}
	matched := false
	for _, command := range service.ExecStartPostArgs {
		if isCoreStartupBarrierExecStartPost(command) && sameStartupCommand(peer.Command, command) {
			matched = true
			break
		}
	}
	if !matched {
		return fmt.Errorf("Core startup barrier peer does not match the loaded ExecStartPost command")
	}
	return nil
}

func isCoreStartupBarrierExecStartPost(args []string) bool {
	return len(args) == 3 && args[0] == "/usr/local/bin/kikimora-core" &&
		args[1] == "wait-startup-barrier" && args[2] == "--timeout=75s"
}

func readCoreStartupBarrierServiceIdentity() (coreStartupBarrierServiceIdentity, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "systemctl", "show", "kikimora-core.service",
		"--property=InvocationID", "--property=ActiveState", "--property=Type",
		"--property=ControlPID", "--property=ControlGroup", "--property=ExecStartPost").Output()
	if err != nil {
		return coreStartupBarrierServiceIdentity{}, fmt.Errorf("systemctl show kikimora-core.service: %w", err)
	}
	values := make(map[string]string)
	for _, line := range strings.Split(string(output), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			values[key] = value
		}
	}
	identity := coreStartupBarrierServiceIdentity{
		InvocationID: values["InvocationID"], ActiveState: values["ActiveState"],
		Type: values["Type"], ControlGroup: values["ControlGroup"],
	}
	if values["ControlPID"] != "" {
		identity.ControlPID, err = strconv.Atoi(values["ControlPID"])
		if err != nil {
			return coreStartupBarrierServiceIdentity{}, fmt.Errorf("parse Core ControlPID: %w", err)
		}
	}
	identity.ExecStartPostArgs, err = parseSystemdExecCommands("ExecStartPost", values["ExecStartPost"])
	if err != nil {
		return coreStartupBarrierServiceIdentity{}, err
	}
	return identity, nil
}

func parseSystemdExecCommands(name, value string) ([][]string, error) {
	var commands [][]string
	remaining := value
	for {
		pathStart := strings.Index(remaining, "path=")
		if pathStart < 0 {
			break
		}
		argvStart := strings.Index(remaining, "argv[]=")
		if argvStart < pathStart {
			return nil, fmt.Errorf("systemd %s entry has no argv", name)
		}
		pathValue := remaining[pathStart+len("path="):]
		pathEnd := strings.Index(pathValue, " ;")
		argvValue := remaining[argvStart+len("argv[]="):]
		argvEnd := strings.Index(argvValue, " ;")
		if pathEnd < 0 || argvEnd < 0 {
			return nil, fmt.Errorf("systemd %s entry is incomplete", name)
		}
		path := strings.TrimSpace(pathValue[:pathEnd])
		args := strings.Fields(strings.TrimSpace(argvValue[:argvEnd]))
		if path == "" || len(args) == 0 || args[0] != path {
			return nil, fmt.Errorf("systemd %s entry does not name its configured executable", name)
		}
		commands = append(commands, args)
		consumed := argvStart + len("argv[]=") + argvEnd
		close := strings.Index(remaining[consumed:], "}")
		if close < 0 {
			break
		}
		remaining = remaining[consumed+close+1:]
	}
	if len(commands) == 0 {
		return nil, fmt.Errorf("systemd unit has no %s command", name)
	}
	return commands, nil
}

func startupPeerProcessStartTime(pid int) (uint64, error) {
	if pid <= 0 {
		return 0, fmt.Errorf("Leshy startup gate peer has an invalid PID")
	}
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, fmt.Errorf("read Leshy startup peer lifetime: %w", err)
	}
	return parseStartupPeerProcessStartTime(string(data))
}

func parseStartupPeerProcessStartTime(stat string) (uint64, error) {
	commEnd := strings.LastIndexByte(stat, ')')
	if commEnd < 0 {
		return 0, fmt.Errorf("parse Leshy startup peer lifetime: malformed proc stat")
	}
	fields := strings.Fields(stat[commEnd+1:])
	const startTimeField = 22 - 3
	if len(fields) <= startTimeField {
		return 0, fmt.Errorf("parse Leshy startup peer lifetime: missing start time")
	}
	startTime, err := strconv.ParseUint(fields[startTimeField], 10, 64)
	if err != nil || startTime == 0 {
		return 0, fmt.Errorf("parse Leshy startup peer lifetime: invalid start time")
	}
	return startTime, nil
}

func waitForLeshyStartup(socket string, timeout time.Duration) error {
	return waitForStartupGate(socket, timeout, "")
}

func waitForCoreStartupBarrier(socket string, timeout time.Duration) error {
	return waitForStartupGate(socket, timeout, coreStartupBarrierPurpose)
}

func waitForStartupGate(socket string, timeout time.Duration, purpose string) error {
	if socket == "" {
		socket = DefaultLeshyStartupGateAddress
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		conn, err := net.DialTimeout("unix", socket, 500*time.Millisecond)
		if err == nil {
			_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
			requestErr := json.NewEncoder(conn).Encode(leshyStartupGateRequest{Version: 1, Purpose: purpose})
			var response leshyStartupGateResponse
			if requestErr == nil {
				requestErr = json.NewDecoder(bufio.NewReader(conn)).Decode(&response)
			}
			_ = conn.Close()
			if requestErr == nil {
				if response.Error != "" {
					return fmt.Errorf("Leshy startup gate: %s", response.Error)
				}
				if response.Ready {
					return nil
				}
			} else if time.Now().After(deadline) {
				return fmt.Errorf("Leshy startup gate did not respond within %s: %w", timeout, requestErr)
			}
		} else if time.Now().After(deadline) {
			return fmt.Errorf("Leshy startup gate did not become ready within %s: %w", timeout, err)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("Leshy startup gate did not become ready within %s", timeout)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func platformReadLeshyServiceIdentity() (leshyServiceIdentity, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "systemctl", "show", "leshy.service",
		"--property=InvocationID", "--property=ActiveState", "--property=Type", "--property=MainPID",
		"--property=ControlPID", "--property=Job", "--property=ControlGroup", "--property=ExecStart",
		"--property=ExecStartPre").Output()
	if err != nil {
		return leshyServiceIdentity{}, fmt.Errorf("systemctl show leshy.service: %w", err)
	}
	values := make(map[string]string)
	for _, line := range strings.Split(string(output), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			values[key] = value
		}
	}
	identity := leshyServiceIdentity{
		InvocationID: values["InvocationID"],
		ActiveState:  values["ActiveState"],
		Type:         values["Type"],
		Job:          values["Job"],
		ControlGroup: values["ControlGroup"],
	}
	if values["MainPID"] != "" {
		identity.MainPID, err = strconv.Atoi(values["MainPID"])
		if err != nil {
			return leshyServiceIdentity{}, fmt.Errorf("parse Leshy MainPID: %w", err)
		}
	}
	if values["ControlPID"] != "" {
		identity.ControlPID, err = strconv.Atoi(values["ControlPID"])
		if err != nil {
			return leshyServiceIdentity{}, fmt.Errorf("parse Leshy ControlPID: %w", err)
		}
	}
	identity.BinaryPath, identity.ExecStartArgs, err = parseSystemdExecCommand("ExecStart", values["ExecStart"])
	if err != nil {
		return leshyServiceIdentity{}, err
	}
	_, identity.ExecStartPreArgs, err = parseSystemdExecCommand("ExecStartPre", values["ExecStartPre"])
	if err != nil {
		return leshyServiceIdentity{}, err
	}
	if len(identity.ExecStartPreArgs) < 2 {
		return leshyServiceIdentity{}, fmt.Errorf("Leshy unit has an incomplete ExecStartPre command")
	}
	if len(identity.ExecStartArgs) < 2 {
		return leshyServiceIdentity{}, fmt.Errorf("Leshy unit has an incomplete ExecStart command")
	}
	identity.ConfigPath = identity.ExecStartArgs[1]
	return identity, nil
}

func parseSystemdExecCommand(name, value string) (string, []string, error) {
	pathStart := strings.Index(value, "path=")
	if pathStart < 0 {
		return "", nil, fmt.Errorf("Leshy unit has no %s path", name)
	}
	pathValue := value[pathStart+len("path="):]
	if end := strings.Index(pathValue, " ;"); end >= 0 {
		pathValue = pathValue[:end]
	}
	path := strings.TrimSpace(pathValue)
	argvStart := strings.Index(value, "argv[]=")
	if argvStart < 0 {
		return "", nil, fmt.Errorf("Leshy unit has no %s argv", name)
	}
	argvValue := value[argvStart+len("argv[]="):]
	if end := strings.Index(argvValue, " ;"); end >= 0 {
		argvValue = argvValue[:end]
	}
	args := strings.Fields(strings.TrimSpace(argvValue))
	if path == "" || len(args) == 0 || args[0] != path {
		return "", nil, fmt.Errorf("Leshy unit %s does not name its configured executable", name)
	}
	return path, args, nil
}

func leshyUnitJob() (id, jobType string, active bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "systemctl", "list-jobs", "--no-legend", "--no-pager").Output()
	if err != nil {
		return "", "", false, fmt.Errorf("systemctl list-jobs: %w", err)
	}
	return parseLeshyUnitJob(string(output))
}

func coreUnitJob() (id, jobType string, active bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "systemctl", "list-jobs", "--no-legend", "--no-pager").Output()
	if err != nil {
		return "", "", false, fmt.Errorf("systemctl list-jobs: %w", err)
	}
	return parseSystemdUnitJob(string(output), "kikimora-core.service")
}

func parseLeshyUnitJob(output string) (id, jobType string, active bool, err error) {
	return parseSystemdUnitJob(output, "leshy.service")
}

func parseSystemdUnitJob(output, unit string) (id, jobType string, active bool, err error) {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		// systemctl list-jobs columns are JOB UNIT TYPE STATE.
		if len(fields) >= 4 && fields[1] == unit {
			return fields[0], fields[2], fields[3] == "running", nil
		}
	}
	return "", "", false, nil
}

// platformStartupRecoveryOldInvocation chooses whether all-off recovery must
// wait for the normal systemd start job or replace an invocation that was
// already running when recovery began. An activating start job is the normal
// ordered startup and is consumed passively.
func platformStartupRecoveryOldInvocation(service leshyServiceIdentity) (string, error) {
	_, jobType, jobActive, err := leshyUnitJob()
	if err != nil {
		return "", err
	}
	return startupRecoveryOldInvocation(service, jobType, jobActive)
}

func platformAwaitLeshyStartupRecovery(
	ctx context.Context,
	permit *leshyReloadPermit,
	bind func(string, string, string) error,
	observer StartupLeshyObserver,
	authorize func(string, string) (bool, error),
) error {
	recoveryCtx, cancel := context.WithTimeout(ctx, 55*time.Second)
	defer cancel()
	deadline := time.Now().Add(45 * time.Second)
	bound := false
	for {
		var service leshyServiceIdentity
		var err error
		if observer != nil {
			service, err = observer.ReadServiceIdentity()
		} else {
			service, err = readLeshyServiceIdentity()
		}
		if err != nil {
			return err
		}
		var jobID, jobType string
		var jobActive bool
		if observer != nil {
			jobID, jobType, jobActive, err = observer.ReadUnitJob()
		} else {
			jobID, jobType, jobActive, err = leshyUnitJob()
		}
		if err != nil {
			return err
		}
		if permit.bindInvocationOnPeer {
			if jobID != "" && (jobType != "start" || jobID != permit.expectedJobID) {
				return fmt.Errorf("the captured normal Leshy start job changed before its startup permit was consumed")
			}
			if jobID == permit.expectedJobID && jobType == "start" && jobActive && service.InvocationID != "" &&
				service.ActiveState == "activating" && service.MainPID == 0 && service.ControlPID > 0 {
				if !bound && observer != nil {
					consumer, ok := observer.(startupLeshyPeerConsumer)
					if !ok || authorize == nil {
						return fmt.Errorf("injected Leshy startup observer cannot consume the authenticated normal-start permit")
					}
					peer := StartupLeshyPeerIdentity{PID: service.ControlPID, InvocationID: service.InvocationID, JobID: jobID}
					consumeAuthorize := func(invocationID, peerJobID string) (bool, error) {
						if invocationID != service.InvocationID || peerJobID != jobID {
							return false, fmt.Errorf("observed Leshy startup peer does not match the captured service invocation and job")
						}
						return authorize(invocationID, peerJobID)
					}
					if err := consumer.ConsumeStartupPermit(peer, consumeAuthorize); err != nil {
						return fmt.Errorf("the observed normal Leshy startup peer rejected its permit: %w", err)
					}
				}
				bound = true
			}
			if service.ActiveState == "active" && service.MainPID > 0 && jobID == "" && !jobActive {
				// The authenticated gate must have claimed this exact job and
				// invocation; verifyLeshyReload checks that claim immediately
				// after this wait, including when the job completed between polls.
				return nil
			}
			if jobID == "" && service.ActiveState == "failed" {
				return fmt.Errorf("the captured normal Leshy start job failed before consuming its startup permit")
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("the normal Leshy start job did not consume the all-off permit within the recovery deadline")
			}
			if err := sleepUntil(recoveryCtx, 100*time.Millisecond); err != nil {
				return err
			}
			continue
		}
		if !bound && jobActive && jobType == "start" && service.InvocationID != "" {
			if err := bind(permit.attemptID, service.InvocationID, jobID); err != nil {
				return err
			}
			bound = true
			if observer != nil {
				consumer, ok := observer.(startupLeshyPeerConsumer)
				if !ok {
					return fmt.Errorf("injected Leshy startup observer cannot consume the startup permit")
				}
				peer := StartupLeshyPeerIdentity{InvocationID: service.InvocationID, JobID: jobID}
				if err := consumer.ConsumeStartupPermit(peer, authorize); err != nil {
					return fmt.Errorf("the observed Leshy startup peer rejected the all-off permit: %w", err)
				}
			}
		}
		if bound && service.ActiveState == "failed" {
			return fmt.Errorf("the normal Leshy start job failed before the invocation became active")
		}
		if bound && service.InvocationID == permit.expectedInvocationID && service.ActiveState == "active" &&
			service.MainPID > 0 && !jobActive {
			return nil
		}
		if !bound && service.ActiveState == "active" && service.MainPID > 0 && !jobActive {
			return fmt.Errorf("Leshy became active without a start job that could consume the all-off permit")
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the normal Leshy start job did not consume the all-off permit within the recovery deadline")
		}
		if err := sleepUntil(recoveryCtx, 100*time.Millisecond); err != nil {
			return err
		}
	}
}

func waitForCoreStartJobCompletion(ctx context.Context) error {
	deadline := time.Now().Add(45 * time.Second)
	for {
		command := exec.CommandContext(ctx, "systemctl", "show", "kikimora-core.service", "--property=ActiveState", "--value")
		output, err := command.Output()
		if err != nil {
			return fmt.Errorf("read kikimora-core.service startup state: %w", err)
		}
		switch strings.TrimSpace(string(output)) {
		case "active":
			return nil
		case "failed", "inactive":
			return fmt.Errorf("kikimora-core.service left startup in state %q", strings.TrimSpace(string(output)))
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("kikimora-core.service did not finish its ordered start job")
		}
		if err := sleepUntil(ctx, 100*time.Millisecond); err != nil {
			return err
		}
	}
}

func platformReloadLeshyForStartupRecovery(ctx context.Context, permit *leshyReloadPermit, bind func(string, string, string) error) (retErr error) {
	return platformReloadLeshyForStartupRecoveryObserved(ctx, permit, bind, nil, nil)
}

func platformReloadLeshyForStartupRecoveryObserved(
	ctx context.Context,
	permit *leshyReloadPermit,
	bind func(string, string, string) error,
	observer StartupLeshyObserver,
	authorize func(string, string) (bool, error),
) (retErr error) {
	recoveryCtx, cancel := context.WithTimeout(ctx, 55*time.Second)
	defer cancel()
	started := false
	completed := false
	defer func() {
		if started && !completed {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer stopCancel()
			if err := stopLeshyForStartupRecovery(stopCtx, observer); err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("stop the unproved Leshy recovery invocation: %w", err))
			}
		}
	}()
	if err := stopLeshyForStartupRecovery(recoveryCtx, observer); err != nil {
		return fmt.Errorf("stop the waiting Leshy invocation before startup recovery: %w", err)
	}
	stopDeadline := time.Now().Add(5 * time.Second)
	for {
		service, err := readObservedLeshyServiceIdentity(observer)
		if err != nil {
			return err
		}
		_, _, jobActive, jobErr := readObservedLeshyUnitJob(observer)
		if jobErr != nil {
			return jobErr
		}
		if (service.ActiveState == "inactive" || service.ActiveState == "failed") &&
			service.MainPID == 0 && service.ControlPID == 0 && !jobActive {
			break
		}
		if time.Now().After(stopDeadline) {
			return fmt.Errorf("the old Leshy start job or ExecStartPre did not stop cleanly")
		}
		if err := sleepUntil(recoveryCtx, 100*time.Millisecond); err != nil {
			return err
		}
	}
	if err := waitForCoreStartJobForStartupRecovery(recoveryCtx, observer); err != nil {
		return fmt.Errorf("wait for core ordering before Leshy start: %w", err)
	}
	if err := startLeshyForStartupRecovery(recoveryCtx, observer); err != nil {
		return fmt.Errorf("queue a new Leshy startup job: %w", err)
	}
	started = true
	if err := platformAwaitLeshyStartupRecovery(recoveryCtx, permit, bind, observer, authorize); err != nil {
		return err
	}
	completed = true
	return nil
}

func readObservedLeshyServiceIdentity(observer StartupLeshyObserver) (leshyServiceIdentity, error) {
	if observer != nil {
		return observer.ReadServiceIdentity()
	}
	return readLeshyServiceIdentity()
}

func readObservedLeshyUnitJob(observer StartupLeshyObserver) (id, jobType string, active bool, err error) {
	if observer != nil {
		return observer.ReadUnitJob()
	}
	return leshyUnitJob()
}

func startupRecoveryDriverForObserver(observer StartupLeshyObserver) (StartupLeshyRecoveryDriver, error) {
	if observer == nil {
		return nil, nil
	}
	driver, ok := observer.(StartupLeshyRecoveryDriver)
	if !ok {
		return nil, fmt.Errorf("injected Leshy startup observer cannot drive startup recovery without mutating systemd")
	}
	return driver, nil
}

func stopLeshyForStartupRecovery(ctx context.Context, observer StartupLeshyObserver) error {
	driver, err := startupRecoveryDriverForObserver(observer)
	if err != nil {
		return err
	}
	if driver != nil {
		return driver.StopLeshyForStartupRecovery(ctx)
	}
	return runSystemctl(ctx, "stop", "leshy.service")
}

func waitForCoreStartJobForStartupRecovery(ctx context.Context, observer StartupLeshyObserver) error {
	driver, err := startupRecoveryDriverForObserver(observer)
	if err != nil {
		return err
	}
	if driver != nil {
		return driver.WaitCoreStartForStartupRecovery(ctx)
	}
	return waitForCoreStartJobCompletion(ctx)
}

func startLeshyForStartupRecovery(ctx context.Context, observer StartupLeshyObserver) error {
	driver, err := startupRecoveryDriverForObserver(observer)
	if err != nil {
		return err
	}
	if driver != nil {
		return driver.StartLeshyForStartupRecovery(ctx)
	}
	return runSystemctl(ctx, "start", "--no-block", "leshy.service")
}

func runSystemctl(ctx context.Context, args ...string) error {
	command := exec.CommandContext(ctx, "systemctl", args...)
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return nil
}

func sleepUntil(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func platformVerifyLeshyProcessIdentity(pid int, binaryPath, configPath string) error {
	service, err := readLeshyServiceIdentity()
	if err != nil {
		return err
	}
	if service.ActiveState != "active" || service.MainPID != pid || service.InvocationID == "" ||
		service.BinaryPath != binaryPath || service.ConfigPath != configPath {
		return fmt.Errorf("Leshy process does not match the active systemd service identity")
	}
	if err := validateStartupLeshyExecStart(service, nil); err != nil {
		return err
	}
	process, err := platformReadLeshyProcessIdentity(pid)
	if err != nil {
		return err
	}
	if err := validateStartupLeshyProcessIdentity(process, service); err != nil {
		return err
	}
	serviceAfter, err := readLeshyServiceIdentity()
	if err != nil || !sameStartupLeshyServiceIdentity(service, serviceAfter) {
		return fmt.Errorf("the Leshy systemd invocation changed during process verification")
	}
	processAfter, err := platformReadLeshyProcessIdentity(pid)
	if err != nil || !sameStartupProcessIdentity(process, processAfter) {
		return fmt.Errorf("the Leshy process changed during identity verification")
	}
	return nil
}

func platformReadLeshyProcessIdentity(pid int) (StartupLeshyProcessIdentity, error) {
	if pid <= 0 {
		return StartupLeshyProcessIdentity{}, fmt.Errorf("Leshy has no running MainPID")
	}
	proc := filepath.Join("/proc", strconv.Itoa(pid))
	cgroup, err := os.ReadFile(filepath.Join(proc, "cgroup"))
	if err != nil {
		return StartupLeshyProcessIdentity{}, fmt.Errorf("read the running Leshy cgroup: %w", err)
	}
	startTime, err := startupPeerProcessStartTime(pid)
	if err != nil {
		return StartupLeshyProcessIdentity{}, err
	}
	return StartupLeshyProcessIdentity{
		PID:            pid,
		StartTimeTicks: startTime,
		Cgroup:         string(cgroup),
	}, nil
}

func platformReadStartupFileIdentity(path string, requireRootOwned bool) (startupFileIdentity, error) {
	if !filepath.IsAbs(path) {
		return startupFileIdentity{}, fmt.Errorf("startup file path is not absolute")
	}
	if requireRootOwned {
		if err := verifyRootControlledStartupPath(path); err != nil {
			return startupFileIdentity{}, err
		}
	}
	pathInfo, err := os.Lstat(path)
	if err != nil {
		return startupFileIdentity{}, fmt.Errorf("inspect startup file %s: %w", path, err)
	}
	if !pathInfo.Mode().IsRegular() {
		return startupFileIdentity{}, fmt.Errorf("startup path %s is not a regular file", path)
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return startupFileIdentity{}, fmt.Errorf("open startup file %s without following links: %w", path, err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	before, err := file.Stat()
	if err != nil {
		return startupFileIdentity{}, fmt.Errorf("stat opened startup file %s: %w", path, err)
	}
	if !before.Mode().IsRegular() || !os.SameFile(pathInfo, before) {
		return startupFileIdentity{}, fmt.Errorf("startup file %s changed while it was opened", path)
	}
	beforeIdentity, err := startupFileIdentityFromInfo(before, [sha256.Size]byte{})
	if err != nil {
		return startupFileIdentity{}, err
	}
	if requireRootOwned && beforeIdentity.Owner != 0 {
		return startupFileIdentity{}, fmt.Errorf("startup file %s is not root-owned", path)
	}
	if before.Mode().Perm()&0o022 != 0 {
		return startupFileIdentity{}, fmt.Errorf("startup file %s is group- or world-writable", path)
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return startupFileIdentity{}, fmt.Errorf("hash startup file %s: %w", path, err)
	}
	var digest [sha256.Size]byte
	copy(digest[:], hasher.Sum(nil))
	after, err := file.Stat()
	if err != nil {
		return startupFileIdentity{}, fmt.Errorf("re-stat opened startup file %s: %w", path, err)
	}
	pathAfter, err := os.Lstat(path)
	if err != nil {
		return startupFileIdentity{}, fmt.Errorf("re-inspect startup file %s: %w", path, err)
	}
	afterIdentity, err := startupFileIdentityFromInfo(after, digest)
	if err != nil {
		return startupFileIdentity{}, err
	}
	if !os.SameFile(before, after) || !os.SameFile(after, pathAfter) ||
		beforeIdentity.Device != afterIdentity.Device || beforeIdentity.Inode != afterIdentity.Inode ||
		beforeIdentity.Size != afterIdentity.Size || beforeIdentity.Mode != afterIdentity.Mode ||
		beforeIdentity.ModTime != afterIdentity.ModTime || beforeIdentity.Owner != afterIdentity.Owner {
		return startupFileIdentity{}, fmt.Errorf("startup file %s changed while it was being identified", path)
	}
	return afterIdentity, nil
}

func startupFileIdentityFromInfo(info os.FileInfo, digest [sha256.Size]byte) (startupFileIdentity, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return startupFileIdentity{}, fmt.Errorf("read startup file ownership and identity")
	}
	return startupFileIdentity{
		SHA256:  digest,
		Device:  uint64(stat.Dev),
		Inode:   stat.Ino,
		Size:    info.Size(),
		Mode:    info.Mode(),
		ModTime: info.ModTime(),
		Owner:   stat.Uid,
	}, nil
}

func verifyRootControlledStartupPath(path string) error {
	for dir := filepath.Dir(filepath.Clean(path)); ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("inspect startup file directory %s: %w", dir, err)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("startup file directory %s is not a real directory", dir)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != 0 || info.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("startup file directory %s is not controlled by root", dir)
		}
		if dir == string(filepath.Separator) {
			return nil
		}
	}
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}
