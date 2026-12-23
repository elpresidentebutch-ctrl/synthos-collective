//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"
)

const (
	hkeyCurrentUser = uintptr(0x80000001)
	keyWrite        = 0x20006
	keySetValue     = 0x0002
	regSZ           = 1
	regDWord        = 4

	regRunSubkey       = `Software\Microsoft\Windows\CurrentVersion\Run`
	regUninstallSubkey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\SynthosCollectiveNode`
	regRunValueName    = "SynthosCollectiveNode"

	wsOverlappedWindow = 0x00CF0000
	wsVisible          = 0x10000000
	wsChild            = 0x40000000
	wsTabStop          = 0x00010000
	bsPushButton       = 0x00000000
	bsDefPushButton    = 0x00000001
	bsAutoCheckBox     = 0x00000003
	ssLeft             = 0x00000000
	wmCreate           = 0x0001
	wmDestroy          = 0x0002
	wmClose            = 0x0010
	wmCommand          = 0x0111
	wmSetFont          = 0x0030
	bmGetCheck         = 0x00F0
	bmSetCheck         = 0x00F1
	bstChecked         = 1
	swShow             = 5
	colorWindow        = 5
	idcArrow           = 32512
	defaultGuiFont     = 17
	mbOK               = 0x00000000
	mbIconInfo         = 0x00000040
	mbIconError        = 0x00000010

	idChkAutoStart = 201
	idBtnAgree     = 202
	idBtnCancel    = 203
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")

	procRegisterClassExW = user32.NewProc("RegisterClassExW")
	procCreateWindowExW  = user32.NewProc("CreateWindowExW")
	procDefWindowProcW   = user32.NewProc("DefWindowProcW")
	procGetMessageW      = user32.NewProc("GetMessageW")
	procTranslateMessage = user32.NewProc("TranslateMessage")
	procDispatchMessageW = user32.NewProc("DispatchMessageW")
	procPostQuitMessage  = user32.NewProc("PostQuitMessage")
	procDestroyWindow    = user32.NewProc("DestroyWindow")
	procShowWindow       = user32.NewProc("ShowWindow")
	procUpdateWindow     = user32.NewProc("UpdateWindow")
	procLoadCursorW      = user32.NewProc("LoadCursorW")
	procSendMessageW     = user32.NewProc("SendMessageW")
	procMessageBoxW      = user32.NewProc("MessageBoxW")
	procGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
	procGetStockObject   = gdi32.NewProc("GetStockObject")

	procRegCreateKeyExW = advapi32.NewProc("RegCreateKeyExW")
	procRegOpenKeyExW   = advapi32.NewProc("RegOpenKeyExW")
	procRegSetValueExW  = advapi32.NewProc("RegSetValueExW")
	procRegDeleteValueW = advapi32.NewProc("RegDeleteValueW")
	procRegDeleteKeyW   = advapi32.NewProc("RegDeleteKeyW")
	procRegCloseKey     = advapi32.NewProc("RegCloseKey")
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     syscall.Handle
	hIcon         syscall.Handle
	hCursor       syscall.Handle
	hbrBackground syscall.Handle
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       syscall.Handle
}

type msgW struct {
	hwnd    syscall.Handle
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      struct{ x, y int32 }
}

type installConsent struct {
	Accepted   bool   `json:"accepted"`
	AcceptedAt string `json:"accepted_at"`
	InstallDir string `json:"install_dir"`
	ExePath    string `json:"exe_path"`
	AutoStart  bool   `json:"auto_start"`
	Version    string `json:"version"`
}

var (
	setupAccepted     bool
	setupAutoStart    = true
	hwndSetupMain     syscall.Handle
	hwndSetupCheckbox syscall.Handle
)

func u16(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}

func consentFilePath() string {
	return filepath.Join(appDir(), "install-consent.json")
}

func defaultInstallDir() string {
	localAppData := os.Getenv("LOCALAPPDATA")
	if localAppData == "" {
		return appDir()
	}
	return filepath.Join(localAppData, "SynthosCollective", "Node")
}

func keepSystemAwakeAllowScreenSleep() {
	// Standard foreground execution without low-level DLL injection or powercfg modification.
}

func spawnDetachedDaemon(exePath string, args []string) error {
	return nil
}

func openBrowser(target string) {
}

// ensureFirstRunConsent shows a clear, user-authorized setup dialog on first launch
// before installing or registering Windows auto-start.
func ensureFirstRunConsent() bool {
	if body, err := os.ReadFile(consentFilePath()); err == nil {
		var c installConsent
		if json.Unmarshal(body, &c) == nil && c.Accepted {
			return true
		}
	}

	setupAccepted = false
	setupAutoStart = true

	hInst, _, _ := procGetModuleHandleW.Call(0)
	cursor, _, _ := procLoadCursorW.Call(0, idcArrow)
	className := u16("SynthosFirstRunSetupWindow")

	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   syscall.NewCallback(setupWndProc),
		hInstance:     syscall.Handle(hInst),
		hCursor:       syscall.Handle(cursor),
		hbrBackground: syscall.Handle(colorWindow + 1),
		lpszClassName: className,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	h, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(u16("SYNTHOS Collective™ Node — First-Run Setup"))),
		wsOverlappedWindow&^0x00040000&^0x00010000,
		220, 160, 560, 410,
		0, 0, hInst, 0,
	)
	hwndSetupMain = syscall.Handle(h)
	procShowWindow.Call(h, swShow)
	procUpdateWindow.Call(h)

	var m msgW
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}

	if !setupAccepted {
		return false
	}

	if err := performUserAuthorizedInstall(setupAutoStart); err != nil {
		procMessageBoxW.Call(0, uintptr(unsafe.Pointer(u16("Setup failed: "+err.Error()))), uintptr(unsafe.Pointer(u16("SYNTHOS Collective™ Node"))), mbOK|mbIconError)
		return false
	}
	return true
}

func setupWndProc(hwnd syscall.Handle, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmCreate:
		font, _, _ := procGetStockObject.Call(defaultGuiFont)
		hInst, _, _ := procGetModuleHandleW.Call(0)

		desc := "SYNTHOS Collective™ Proof-of-Uptime Node (v1.3.0)\r\n\r\n" +
			"What this application does:\r\n" +
			"  • Runs in user space with NO open inbound network ports.\r\n" +
			"  • Creates a local Ed25519 node key in %AppData%\\SynthosCollective.\r\n" +
			"  • Sends signed uptime heartbeats every 15 seconds and validates block proposals.\r\n" +
			"  • Does NOT mine cryptocurrency, ask for passwords, or access wallets.\r\n\r\n" +
			"Installation & Uninstall:\r\n" +
			"  • Installs to %LocalAppData%\\SynthosCollective\\Node\\silentnode.exe\r\n" +
			"  • Adds a standard entry in Windows Settings > Apps > Installed apps.\r\n" +
			"  • You can uninstall anytime via Windows Settings or `silentnode.exe --uninstall`."

		lbl, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("STATIC"))), uintptr(unsafe.Pointer(u16(desc))),
			wsChild|wsVisible|ssLeft, 24, 20, 496, 225, uintptr(hwnd), 0, hInst, 0)
		procSendMessageW.Call(lbl, wmSetFont, font, 1)

		chk, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("BUTTON"))), uintptr(unsafe.Pointer(u16("Start automatically when I sign in to Windows (HKCU Run)"))),
			wsChild|wsVisible|wsTabStop|bsAutoCheckBox, 24, 258, 496, 24, uintptr(hwnd), idChkAutoStart, hInst, 0)
		hwndSetupCheckbox = syscall.Handle(chk)
		procSendMessageW.Call(chk, wmSetFont, font, 1)
		procSendMessageW.Call(chk, bmSetCheck, bstChecked, 0)

		bAgree, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("BUTTON"))), uintptr(unsafe.Pointer(u16("I Agree & Install"))),
			wsChild|wsVisible|wsTabStop|bsDefPushButton, 260, 310, 145, 34, uintptr(hwnd), idBtnAgree, hInst, 0)
		procSendMessageW.Call(bAgree, wmSetFont, font, 1)

		bCancel, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("BUTTON"))), uintptr(unsafe.Pointer(u16("Cancel"))),
			wsChild|wsVisible|wsTabStop|bsPushButton, 415, 310, 105, 34, uintptr(hwnd), idBtnCancel, hInst, 0)
		procSendMessageW.Call(bCancel, wmSetFont, font, 1)
		return 0

	case wmCommand:
		switch uint16(wParam & 0xffff) {
		case idBtnAgree:
			checked, _, _ := procSendMessageW.Call(uintptr(hwndSetupCheckbox), bmGetCheck, 0, 0)
			setupAutoStart = checked == bstChecked
			setupAccepted = true
			procDestroyWindow.Call(uintptr(hwnd))
		case idBtnCancel:
			setupAccepted = false
			procDestroyWindow.Call(uintptr(hwnd))
		}
		return 0

	case wmClose:
		setupAccepted = false
		procDestroyWindow.Call(uintptr(hwnd))
		return 0

	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return ret
}

func performUserAuthorizedInstall(autoStart bool) error {
	installDir := defaultInstallDir()
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		return err
	}
	installedExe := filepath.Join(installDir, "silentnode.exe")

	if currentExe, err := os.Executable(); err == nil {
		if !samePath(currentExe, installedExe) {
			if err := copyFile(currentExe, installedExe); err != nil {
				return fmt.Errorf("copy binary: %w", err)
			}
		}
	}

	if err := registerUninstallEntry(installDir, installedExe); err != nil {
		return fmt.Errorf("register uninstall entry: %w", err)
	}

	if autoStart {
		if err := registerAutoStart(installedExe); err != nil {
			return fmt.Errorf("register auto-start: %w", err)
		}
	}

	if err := os.MkdirAll(appDir(), 0o700); err != nil {
		return err
	}
	consent := installConsent{
		Accepted:   true,
		AcceptedAt: time.Now().UTC().Format(time.RFC3339),
		InstallDir: installDir,
		ExePath:    installedExe,
		AutoStart:  autoStart,
		Version:    "1.3.0.0",
	}
	body, _ := json.MarshalIndent(consent, "", "  ")
	return os.WriteFile(consentFilePath(), body, 0o600)
}

func registerAutoStart(exePath string) error {
	var hKey uintptr
	r, _, err := procRegCreateKeyExW.Call(
		hkeyCurrentUser,
		uintptr(unsafe.Pointer(u16(regRunSubkey))),
		0, 0, 0, keyWrite, 0,
		uintptr(unsafe.Pointer(&hKey)), 0,
	)
	if r != 0 {
		return fmt.Errorf("RegCreateKeyExW Run failed (%d): %v", r, err)
	}
	defer procRegCloseKey.Call(hKey)

	cmdLine := fmt.Sprintf(`"%s" --foreground`, exePath)
	return regSetSZ(hKey, regRunValueName, cmdLine)
}

func registerUninstallEntry(installDir, exePath string) error {
	var hKey uintptr
	r, _, err := procRegCreateKeyExW.Call(
		hkeyCurrentUser,
		uintptr(unsafe.Pointer(u16(regUninstallSubkey))),
		0, 0, 0, keyWrite, 0,
		uintptr(unsafe.Pointer(&hKey)), 0,
	)
	if r != 0 {
		return fmt.Errorf("RegCreateKeyExW Uninstall failed (%d): %v", r, err)
	}
	defer procRegCloseKey.Call(hKey)

	_ = regSetSZ(hKey, "DisplayName", "SYNTHOS Collective™ Node")
	_ = regSetSZ(hKey, "Publisher", "SYNTHOS Collective™")
	_ = regSetSZ(hKey, "DisplayVersion", "1.3.0.0")
	_ = regSetSZ(hKey, "InstallLocation", installDir)
	_ = regSetSZ(hKey, "UninstallString", fmt.Sprintf(`"%s" --uninstall`, exePath))
	_ = regSetDWORD(hKey, "NoModify", 1)
	_ = regSetDWORD(hKey, "NoRepair", 1)
	return nil
}

func uninstallNode() error {
	// Remove HKCU Run auto-start entry
	var hRunKey uintptr
	if r, _, _ := procRegOpenKeyExW.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(u16(regRunSubkey))), 0, keySetValue, uintptr(unsafe.Pointer(&hRunKey))); r == 0 {
		_, _, _ = procRegDeleteValueW.Call(hRunKey, uintptr(unsafe.Pointer(u16(regRunValueName))))
		_, _, _ = procRegCloseKey.Call(hRunKey)
	}

	// Remove Add/Remove Programs entry
	_, _, _ = procRegDeleteKeyW.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(u16(regUninstallSubkey))))

	// Remove legacy Startup folder shortcut if present
	if appData := os.Getenv("APPDATA"); appData != "" {
		legacyShortcut := filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", "Synthos Background Node.lnk")
		_ = os.Remove(legacyShortcut)
	}

	// Remove consent marker (preserve silent-node-key.json so node identity is not lost)
	_ = os.Remove(consentFilePath())

	msg := fmt.Sprintf(
		"SYNTHOS Collective™ Node has been uninstalled from Windows startup and Apps & Features.\n\nYour node key backup remains safely preserved at:\n%s",
		keyPath(),
	)
	fmt.Println(msg)
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(u16(msg))), uintptr(unsafe.Pointer(u16("SYNTHOS Collective™ Node — Uninstalled"))), mbOK|mbIconInfo)
	return nil
}

func regSetSZ(hKey uintptr, name, value string) error {
	u16Val, err := syscall.UTF16FromString(value)
	if err != nil {
		return err
	}
	r, _, callErr := procRegSetValueExW.Call(
		hKey,
		uintptr(unsafe.Pointer(u16(name))),
		0,
		regSZ,
		uintptr(unsafe.Pointer(&u16Val[0])),
		uintptr(len(u16Val)*2),
	)
	if r != 0 {
		return fmt.Errorf("RegSetValueExW %s failed (%d): %v", name, r, callErr)
	}
	return nil
}

func regSetDWORD(hKey uintptr, name string, value uint32) error {
	r, _, callErr := procRegSetValueExW.Call(
		hKey,
		uintptr(unsafe.Pointer(u16(name))),
		0,
		regDWord,
		uintptr(unsafe.Pointer(&value)),
		4,
	)
	if r != 0 {
		return fmt.Errorf("RegSetValueExW %s failed (%d): %v", name, r, callErr)
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

func samePath(a, b string) bool {
	ca, errA := filepath.Abs(a)
	cb, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return a == b
	}
	return syscall.StringToUTF16(ca)[0] == syscall.StringToUTF16(cb)[0] && filepath.Clean(ca) == filepath.Clean(cb)
}
