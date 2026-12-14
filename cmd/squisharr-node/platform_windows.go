//go:build windows

package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/crocokyle/Squisharr/internal/version"
	"golang.org/x/sys/windows/registry"
)

const (
	windowsRunRegKey       = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	windowsRunRegValue     = "SquisharrNode"
	windowsUninstallSubKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\SquisharrNode`

	swHide = 0
	swShow = 5

	wmDestroy     = 0x0002
	wmCommand     = 0x0111
	wmRButtonUp   = 0x0205
	wmLButtonDbl  = 0x0203
	wmAppTray     = 0x8000 + 1
	nimAdd        = 0x00000000
	nimDelete     = 0x00000002
	nifMessage    = 0x00000001
	nifIcon       = 0x00000002
	nifTip        = 0x00000004
	mfString      = 0x00000000
	tpmBottomAlign = 0x0020
	tpmLeftAlign  = 0x0000
	idiApplication = 32512

	cmdShowConsole = 1001
	cmdHideConsole = 1002
	cmdQuitNode    = 1003
)

var (
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	user32                 = syscall.NewLazyDLL("user32.dll")
	shell32                = syscall.NewLazyDLL("shell32.dll")
	procGetConsoleWindow   = kernel32.NewProc("GetConsoleWindow")
	procGetModuleHandleW   = kernel32.NewProc("GetModuleHandleW")
	procShowWindow         = user32.NewProc("ShowWindow")
	procRegisterClassExW   = user32.NewProc("RegisterClassExW")
	procCreateWindowExW    = user32.NewProc("CreateWindowExW")
	procDestroyWindow      = user32.NewProc("DestroyWindow")
	procDefWindowProcW     = user32.NewProc("DefWindowProcW")
	procGetMessageW        = user32.NewProc("GetMessageW")
	procTranslateMessage   = user32.NewProc("TranslateMessage")
	procDispatchMessageW   = user32.NewProc("DispatchMessageW")
	procPostMessageW       = user32.NewProc("PostMessageW")
	procPostQuitMessage    = user32.NewProc("PostQuitMessage")
	procLoadIconW          = user32.NewProc("LoadIconW")
	procCreatePopupMenu    = user32.NewProc("CreatePopupMenu")
	procAppendMenuW        = user32.NewProc("AppendMenuW")
	procDestroyMenu        = user32.NewProc("DestroyMenu")
	procTrackPopupMenu     = user32.NewProc("TrackPopupMenu")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procGetCursorPos       = user32.NewProc("GetCursorPos")
	procShellNotifyIconW   = shell32.NewProc("Shell_NotifyIconW")
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type point struct {
	X int32
	Y int32
}

type msg struct {
	HWND    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
}

var (
	trayMu     sync.Mutex
	trayHWND   uintptr
	trayActive bool
	trayOnQuit func()
)

func installedNodeExePath() string {
	return filepath.Join(nodeInstallDir(), "squisharr-node.exe")
}

// ensureLightweightInstall copies squisharr-node into %LocalAppData%\squisharr\squisharr-node.exe
// when launched from Downloads or another temporary folder so startup entries persist cleanly.
func ensureLightweightInstall() {
	if isRunningAsService() {
		return
	}
	exePath, err := os.Executable()
	if err != nil {
		return
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	if strings.HasSuffix(strings.ToLower(exePath), ".test.exe") {
		return
	}
	target := installedNodeExePath()
	defer func() {
		if isServiceInstalled() || hasWindowsUninstallEntry(registry.LOCAL_MACHINE) {
			unregisterWindowsUninstallEntry(registry.CURRENT_USER)
			return
		}
		registerWindowsUninstallEntry(registry.CURRENT_USER, target, filepath.Dir(target))
	}()
	if strings.EqualFold(filepath.Clean(exePath), filepath.Clean(target)) {
		return
	}
	srcInfo, err := os.Stat(exePath)
	if err != nil {
		return
	}
	if dstInfo, err := os.Stat(target); err == nil && dstInfo.Size() == srcInfo.Size() {
		return
	}
	if err := copyFileAtomic(exePath, target); err != nil {
		log.Printf("lightweight install warning (%s): %v", target, err)
		return
	}
	log.Printf("Installed squisharr-node to %s", target)
}

func registerWindowsUninstallEntry(root registry.Key, exePath, installDir string) {
	k, _, err := registry.CreateKey(root, windowsUninstallSubKey, registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	_ = k.SetStringValue("DisplayName", "Squisharr Remote Node")
	_ = k.SetStringValue("DisplayVersion", version.Version)
	_ = k.SetStringValue("Publisher", "Squisharr")
	_ = k.SetStringValue("InstallLocation", installDir)
	_ = k.SetStringValue("DisplayIcon", exePath)
	_ = k.SetStringValue("UninstallString", fmt.Sprintf(`"%s" --uninstall`, exePath))
	_ = k.SetDWordValue("NoModify", 1)
	_ = k.SetDWordValue("NoRepair", 1)
	if info, err := os.Stat(exePath); err == nil {
		kb := uint32(info.Size() / 1024)
		if kb == 0 {
			kb = 1
		}
		_ = k.SetDWordValue("EstimatedSize", kb)
	}
}

func hasWindowsUninstallEntry(root registry.Key) bool {
	k, err := registry.OpenKey(root, windowsUninstallSubKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	k.Close()
	return true
}

func unregisterWindowsUninstallEntry(root registry.Key) {
	_ = registry.DeleteKey(root, windowsUninstallSubKey)
}

func isPathWithinDir(path, dir string) bool {
	cleanPath := strings.ToLower(filepath.Clean(path))
	cleanDir := strings.ToLower(filepath.Clean(dir))
	if cleanPath == cleanDir {
		return true
	}
	return strings.HasPrefix(cleanPath, cleanDir+string(os.PathSeparator))
}

func stopOtherNodeProcesses() {
	pid := os.Getpid()
	cmd := exec.Command("taskkill", "/F", "/FI", fmt.Sprintf("PID ne %d", pid), "/IM", "squisharr-node.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Run()
}

func scheduleDirCleanup(dir string) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	// Use ping instead of timeout (timeout fails when stdin is redirected in GUI/service launches)
	// and run from TempDir so cmd.exe doesn't hold an open handle to dir.
	cmd := exec.Command("cmd.exe", "/c", fmt.Sprintf(`ping -n 3 127.0.0.1 >nul & rmdir /s /q "%s"`, dir))
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Start()
}

func uninstallNodeApp() error {
	// If a system service or HKLM entry is present and we lack elevation, re-launch elevated once
	// so HKLM, the Windows service, and ProgramData can all be removed cleanly.
	if isServiceInstalled() || hasWindowsUninstallEntry(registry.LOCAL_MACHINE) {
		if err := uninstallSystemService(); err != nil {
			return err
		}
	}

	stopOtherNodeProcesses()
	_ = setStartupEnabled(false)
	unregisterWindowsUninstallEntry(registry.CURRENT_USER)
	unregisterWindowsUninstallEntry(registry.LOCAL_MACHINE)

	userDir := nodeInstallDir()
	sysDir := systemNodeConfigDir()
	exePath, _ := os.Executable()
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}

	for _, dir := range []string{userDir, sysDir} {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		if isPathWithinDir(exePath, dir) {
			scheduleDirCleanup(dir)
		} else if err := os.RemoveAll(dir); err != nil && os.IsPermission(err) {
			// Best-effort retry via elevated cleanup if ProgramData is locked.
			_ = runElevatedSelf("--uninstall")
			return nil
		}
	}
	log.Printf("Uninstalled Squisharr Remote Node")
	return nil
}

func setStartupEnabled(enabled bool) error {
	exePath := installedNodeExePath()
	if _, err := os.Stat(exePath); err != nil {
		exePath, err = os.Executable()
		if err != nil {
			return err
		}
		if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
			exePath = resolved
		}
	}
	if enabled {
		cmd := exec.Command("reg", "add", windowsRunRegKey, "/v", windowsRunRegValue, "/t", "REG_SZ", "/d", fmt.Sprintf(`"%s"`, exePath), "/f")
		return cmd.Run()
	}
	cmd := exec.Command("reg", "delete", windowsRunRegKey, "/v", windowsRunRegValue, "/f")
	_ = cmd.Run() // ignore error if key wasn't present
	return nil
}

func setConsoleVisible(visible bool) {
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		return
	}
	if visible {
		_, _, _ = procShowWindow.Call(hwnd, swShow)
	} else {
		_, _, _ = procShowWindow.Call(hwnd, swHide)
	}
}

func applyRunMode(mode, nodeID string, onQuit func()) {
	if mode == "tray" {
		setConsoleVisible(false)
		startTrayIcon(nodeID, onQuit)
	} else {
		stopTrayIcon()
		setConsoleVisible(true)
	}
}

func startTrayIcon(nodeID string, onQuit func()) {
	trayMu.Lock()
	if trayActive {
		trayMu.Unlock()
		return
	}
	trayActive = true
	trayOnQuit = onQuit
	trayMu.Unlock()

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		className, _ := syscall.UTF16PtrFromString("SquisharrNodeTrayClass")
		wndProc := syscall.NewCallback(func(hwnd uintptr, uMsg uint32, wParam, lParam uintptr) uintptr {
			switch uMsg {
			case wmAppTray:
				switch lParam {
				case wmLButtonDbl:
					setConsoleVisible(true)
				case wmRButtonUp:
					showTrayMenu(hwnd)
				}
				return 0
			case wmCommand:
				switch wParam & 0xFFFF {
				case cmdShowConsole:
					setConsoleVisible(true)
				case cmdHideConsole:
					setConsoleVisible(false)
				case cmdQuitNode:
					trayMu.Lock()
					q := trayOnQuit
					trayMu.Unlock()
					if q != nil {
						q()
					}
					_, _, _ = procDestroyWindow.Call(hwnd)
				}
				return 0
			case wmDestroy:
				removeNotifyIcon(hwnd)
				_, _, _ = procPostQuitMessage.Call(0)
				return 0
			}
			ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(uMsg), wParam, lParam)
			return ret
		})

		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   wndProc,
			lpszClassName: className,
		}
		_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

		title, _ := syscall.UTF16PtrFromString("Squisharr Node")
		hwnd, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(title)), 0, 0, 0, 0, 0, 0, 0, 0, 0)
		if hwnd == 0 {
			trayMu.Lock()
			trayActive = false
			trayMu.Unlock()
			return
		}

		trayMu.Lock()
		trayHWND = hwnd
		trayMu.Unlock()

		icon := loadNodeAppIcon()
		var nid notifyIconDataW
		nid.cbSize = uint32(unsafe.Sizeof(nid))
		nid.hWnd = hwnd
		nid.uID = 1
		nid.uFlags = nifMessage | nifIcon | nifTip
		nid.uCallbackMessage = wmAppTray
		nid.hIcon = icon
		tip := fmt.Sprintf("Squisharr Node (%s)", nodeID)
		copy(nid.szTip[:], syscall.StringToUTF16(tip))
		_, _, _ = procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))

		var m msg
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}

		trayMu.Lock()
		trayHWND = 0
		trayActive = false
		trayMu.Unlock()
	}()
}

func loadNodeAppIcon() uintptr {
	hMod, _, _ := procGetModuleHandleW.Call(0)
	if hMod != 0 {
		if icon, _, _ := procLoadIconW.Call(hMod, 1); icon != 0 {
			return icon
		}
	}
	icon, _, _ := procLoadIconW.Call(0, uintptr(idiApplication))
	return icon
}

func removeNotifyIcon(hwnd uintptr) {
	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = hwnd
	nid.uID = 1
	_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

func stopTrayIcon() {
	trayMu.Lock()
	hwnd := trayHWND
	trayMu.Unlock()
	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(hwnd, wmDestroy, 0, 0)
	}
}

func showTrayMenu(hwnd uintptr) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	sShow, _ := syscall.UTF16PtrFromString("Show Console")
	sHide, _ := syscall.UTF16PtrFromString("Hide Console")
	sQuit, _ := syscall.UTF16PtrFromString("Quit")
	_, _, _ = procAppendMenuW.Call(menu, mfString, cmdShowConsole, uintptr(unsafe.Pointer(sShow)))
	_, _, _ = procAppendMenuW.Call(menu, mfString, cmdHideConsole, uintptr(unsafe.Pointer(sHide)))
	_, _, _ = procAppendMenuW.Call(menu, mfString, cmdQuitNode, uintptr(unsafe.Pointer(sQuit)))

	var pt point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(hwnd)
	_, _, _ = procTrackPopupMenu.Call(menu, tpmBottomAlign|tpmLeftAlign, uintptr(pt.X), uintptr(pt.Y), 0, hwnd, 0)
}
