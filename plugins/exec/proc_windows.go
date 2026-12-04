//go:build windows

package exec

import (
	"os/exec"
	"strconv"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// procTree is the process tree of a started shell: the shell and every
// process it starts, including those whose parent has already exited. The
// processes are kept in a Job Object; without one (it could not be set up)
// only the shell and its live descendants are reached.
type procTree struct {
	pid int

	mu       sync.Mutex
	job      windows.Handle // 0 when there is no Job Object
	released bool
}

// prepareTree sets cmd up, before Start, to start a process tree. The shell
// starts suspended, so it starts no process before it is in the Job Object.
func prepareTree(cmd *exec.Cmd) {
	cmd.SysProcAttr = &windows.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
}

// attachTree puts cmd's shell into a new Job Object and resumes it, right
// after Start.
func attachTree(cmd *exec.Cmd) *procTree {
	t := &procTree{pid: cmd.Process.Pid}
	if job, err := newJobObject(uint32(t.pid)); err == nil {
		t.job = job
	}
	resumeProcess(uint32(t.pid))
	return t
}

func newJobObject(pid uint32) (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	p, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err == nil {
		err = windows.AssignProcessToJobObject(job, p)
		windows.CloseHandle(p)
	}
	if err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

// resumeProcess resumes every thread of a suspended process.
func resumeProcess(pid uint32) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return
	}
	defer windows.CloseHandle(snap)
	te := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(snap, &te); err == nil; err = windows.Thread32Next(snap, &te) {
		if te.OwnerProcessID != pid {
			continue
		}
		th, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, te.ThreadID)
		if err != nil {
			continue
		}
		windows.ResumeThread(th)
		windows.CloseHandle(th)
	}
}

func (t *procTree) kill() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.released {
		return nil
	}
	if t.job != 0 {
		return windows.TerminateJobObject(t.job, 1)
	}
	return exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(t.pid)).Run()
}

// jobBasicAccounting is JOBOBJECT_BASIC_ACCOUNTING_INFORMATION.
type jobBasicAccounting struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

// alive reports whether any process of the tree is still running.
func (t *procTree) alive() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.released || t.job == 0 {
		return false
	}
	var info jobBasicAccounting
	err := windows.QueryInformationJobObject(t.job, windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil)
	return err == nil && info.ActiveProcesses > 0
}

// release frees what the tree holds; the tree must not be used afterwards.
func (t *procTree) release() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.released && t.job != 0 {
		windows.CloseHandle(t.job)
	}
	t.released = true
}

// startDetachedCmd starts a command built by newCmd on a hidden console of
// its own, outside loam's process group and, when allowed, outside any Job
// Object loam runs in.
func startDetachedCmd(newCmd func() *exec.Cmd) (*exec.Cmd, error) {
	// DETACHED_PROCESS would leave powershell without a console, and it
	// exits at once
	flags := uint32(windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW)
	cmd := newCmd()
	cmd.SysProcAttr = &windows.SysProcAttr{CreationFlags: flags | windows.CREATE_BREAKAWAY_FROM_JOB}
	if err := cmd.Start(); err == nil {
		return cmd, nil
	}
	// the Job Object loam runs in does not allow breaking away
	cmd = newCmd()
	cmd.SysProcAttr = &windows.SysProcAttr{CreationFlags: flags}
	return cmd, cmd.Start()
}
