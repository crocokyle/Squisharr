//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const windowsServiceName = "SquisharrNode"

var procShellExecuteW = shell32.NewProc("ShellExecuteW")

func isRunningAsService() bool {
	ok, err := svc.IsWindowsService()
	return err == nil && ok
}

type windowsNodeService struct {
	runFn func(context.Context)
}

func (s *windowsNodeService) Execute(_ []string, r <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	const cmdsAccepted = svc.AcceptStop | svc.AcceptShutdown
	changes <- svc.Status{State: svc.StartPending}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.runFn(ctx)
	}()

	changes <- svc.Status{State: svc.Running, Accepts: cmdsAccepted}

	for {
		select {
		case <-done:
			cancel()
			changes <- svc.Status{State: svc.StopPending}
			return false, 0
		case c := <-r:
			switch c.Cmd {
			case svc.Interrogate:
				changes <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				changes <- svc.Status{State: svc.StopPending}
				cancel()
				<-done
				return false, 0
			}
		}
	}
}

func runAsServiceIfApplicable(runFn func(context.Context)) (bool, error) {
	if !isRunningAsService() {
		return false, nil
	}
	return true, svc.Run(windowsServiceName, &windowsNodeService{runFn: runFn})
}

func isAccessDenied(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		strings.Contains(strings.ToLower(err.Error()), "access is denied")
}

func runElevatedSelf(args ...string) error {
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	quoted := make([]string, 0, len(args))
	for _, a := range args {
		quoted = append(quoted, fmt.Sprintf(`"%s"`, strings.ReplaceAll(a, `"`, `\"`)))
	}
	verbPtr, _ := syscall.UTF16PtrFromString("runas")
	filePtr, _ := syscall.UTF16PtrFromString(exePath)
	paramPtr, _ := syscall.UTF16PtrFromString(strings.Join(quoted, " "))
	dirPtr, _ := syscall.UTF16PtrFromString(filepath.Dir(exePath))
	ret, _, callErr := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(filePtr)),
		uintptr(unsafe.Pointer(paramPtr)),
		uintptr(unsafe.Pointer(dirPtr)),
		swHide,
	)
	if ret <= 32 {
		return fmt.Errorf("UAC elevation failed (code=%d): %v", ret, callErr)
	}
	return nil
}

func installSystemService(serverAddr, nodeID, cacheDir string) error {
	m, err := mgr.Connect()
	if err != nil {
		if isAccessDenied(err) {
			args := []string{"--install-service"}
			if serverAddr != "" {
				args = append(args, "--server", serverAddr)
			}
			if nodeID != "" {
				args = append(args, "--node-id", nodeID)
			}
			if cacheDir != "" {
				args = append(args, "--cache-dir", cacheDir)
			}
			return runElevatedSelf(args...)
		}
		return fmt.Errorf("connect to Windows service manager: %w", err)
	}
	defer m.Disconnect()

	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}

	sysDir := systemNodeConfigDir()
	svcExe := filepath.Join(sysDir, "squisharr-node.exe")
	if !strings.EqualFold(filepath.Clean(exePath), filepath.Clean(svcExe)) {
		if err := copyFileAtomic(exePath, svcExe); err != nil {
			return fmt.Errorf("copy service binary to %s: %w", svcExe, err)
		}
	}

	cfg := buildSystemServiceConfig(serverAddr, nodeID, cacheDir)
	if cfg.ServerURL != "" || cfg.NodeID != "" || cfg.CacheDir != "" {
		if err := saveNodeConfig(sysDir, cfg); err != nil {
			return fmt.Errorf("save service config: %w", err)
		}
	}
	_ = os.MkdirAll(cfg.CacheDir, 0o755)

	binPath := fmt.Sprintf(`"%s" --config-dir "%s"`, svcExe, sysDir)
	svcCfg := mgr.Config{
		DisplayName:      "Squisharr Remote Node",
		Description:      "Runs Squisharr distributed media transcoding jobs as SYSTEM without requiring user login.",
		StartType:        mgr.StartAutomatic,
		ServiceStartName: "", // LocalSystem (NT AUTHORITY\SYSTEM)
		BinaryPathName:   binPath,
	}

	s, err := m.OpenService(windowsServiceName)
	if err != nil {
		s, err = m.CreateService(windowsServiceName, svcExe, svcCfg, "--config-dir", sysDir)
		if err != nil {
			return fmt.Errorf("create service %s: %w", windowsServiceName, err)
		}
	} else {
		if err := s.UpdateConfig(svcCfg); err != nil {
			s.Close()
			return fmt.Errorf("update service %s config: %w", windowsServiceName, err)
		}
	}
	defer s.Close()

	// Configure automatic restart on failure so self-updates restart cleanly.
	_ = exec.Command("sc", "failure", windowsServiceName, "reset=", "60", "actions=", "restart/2000/restart/2000/restart/2000").Run()
	unregisterWindowsUninstallEntry(registry.CURRENT_USER)
	registerWindowsUninstallEntry(registry.LOCAL_MACHINE, svcExe, sysDir)

	st, err := s.Query()
	if err == nil && st.State != svc.Running {
		if err := s.Start(); err != nil {
			return fmt.Errorf("start service %s: %w", windowsServiceName, err)
		}
	}
	log.Printf("Installed and started Windows service %s (SYSTEM) using %s", windowsServiceName, sysDir)
	return nil
}

func uninstallSystemService() error {
	m, err := mgr.Connect()
	if err != nil {
		if isAccessDenied(err) {
			return runElevatedSelf("--uninstall-service")
		}
		return fmt.Errorf("connect to Windows service manager: %w", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(windowsServiceName)
	if err != nil {
		return nil // already absent
	}
	defer s.Close()

	if st, qerr := s.Query(); qerr == nil && st.State != svc.Stopped {
		_, _ = s.Control(svc.Stop)
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			time.Sleep(300 * time.Millisecond)
			if cur, cerr := s.Query(); cerr != nil || cur.State == svc.Stopped {
				break
			}
		}
	}
	if err := s.Delete(); err != nil {
		return fmt.Errorf("delete service %s: %w", windowsServiceName, err)
	}
	unregisterWindowsUninstallEntry(registry.LOCAL_MACHINE)
	log.Printf("Uninstalled Windows service %s", windowsServiceName)
	return nil
}

func isServiceInstalled() bool {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(scm)
	namePtr, err := windows.UTF16PtrFromString(windowsServiceName)
	if err != nil {
		return false
	}
	svcHandle, err := windows.OpenService(scm, namePtr, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return false
	}
	_ = windows.CloseServiceHandle(svcHandle)
	return true
}

func isServiceRunning() bool {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(scm)
	namePtr, err := windows.UTF16PtrFromString(windowsServiceName)
	if err != nil {
		return false
	}
	svcHandle, err := windows.OpenService(scm, namePtr, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(svcHandle)
	var st windows.SERVICE_STATUS
	if err := windows.QueryServiceStatus(svcHandle, &st); err != nil {
		return false
	}
	return st.CurrentState == windows.SERVICE_RUNNING || st.CurrentState == windows.SERVICE_START_PENDING
}

func setServiceEnabled(enabled bool, serverAddr, nodeID, cacheDir string) error {
	if enabled {
		if isRunningAsService() || isServiceInstalled() {
			return nil
		}
		return installSystemService(serverAddr, nodeID, cacheDir)
	}
	if !isRunningAsService() && !isServiceInstalled() {
		return nil
	}
	return uninstallSystemService()
}
