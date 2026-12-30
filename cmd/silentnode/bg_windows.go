//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"synthos-collective/internal/wallet"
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
	wsBorder           = 0x00800000
	esPassword         = 0x0020
	esAutoHScroll      = 0x0080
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

	idChkAutoStart   = 201
	idBtnAgree       = 202
	idBtnCancel      = 203
	idEditWalletPass = 204
	idBtnRestore     = 205
	idEditPhrase     = 206
	idEditNewPass    = 207
	idBtnDoRestore   = 208
	idBtnCancelRest  = 209
	esMultiline      = 0x0004
	esAutoVScroll    = 0x0040
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")

	procRegisterClassExW         = user32.NewProc("RegisterClassExW")
	procCreateWindowExW          = user32.NewProc("CreateWindowExW")
	procDefWindowProcW           = user32.NewProc("DefWindowProcW")
	procGetMessageW              = user32.NewProc("GetMessageW")
	procTranslateMessage         = user32.NewProc("TranslateMessage")
	procDispatchMessageW         = user32.NewProc("DispatchMessageW")
	procPostQuitMessage          = user32.NewProc("PostQuitMessage")
	procDestroyWindow            = user32.NewProc("DestroyWindow")
	procShowWindow               = user32.NewProc("ShowWindow")
	procUpdateWindow             = user32.NewProc("UpdateWindow")
	procLoadCursorW              = user32.NewProc("LoadCursorW")
	procLoadIconW                = user32.NewProc("LoadIconW")
	procSendMessageW             = user32.NewProc("SendMessageW")
	procGetWindowTextW           = user32.NewProc("GetWindowTextW")
	procGetWindowTextLengthW     = user32.NewProc("GetWindowTextLengthW")
	procMessageBoxW              = user32.NewProc("MessageBoxW")
	procCreatePopupMenu          = user32.NewProc("CreatePopupMenu")
	procAppendMenuW              = user32.NewProc("AppendMenuW")
	procTrackPopupMenu           = user32.NewProc("TrackPopupMenu")
	procDestroyMenu              = user32.NewProc("DestroyMenu")
	procGetCursorPos             = user32.NewProc("GetCursorPos")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
	procGetModuleHandleW         = kernel32.NewProc("GetModuleHandleW")
	procSetThreadExecutionState  = kernel32.NewProc("SetThreadExecutionState")
	procGetStockObject           = gdi32.NewProc("GetStockObject")
	procShellNotifyIconW         = shell32.NewProc("Shell_NotifyIconW")
	procShellExecuteW            = shell32.NewProc("ShellExecuteW")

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
	setupWalletPass   string
	hwndSetupMain     syscall.Handle
	hwndSetupCheckbox syscall.Handle
	hwndSetupPassEdit syscall.Handle
	hwndRestPhrase    syscall.Handle
	hwndRestPass      syscall.Handle
	restoreDoneAddr   string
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
	const (
		esContinuous     = 0x80000000
		esSystemRequired = 0x00000001
	)
	// Keep the system awake for uptime proving while allowing the display/screen to sleep.
	_, _, _ = procSetThreadExecutionState.Call(uintptr(esContinuous | esSystemRequired))
}

func spawnDetachedDaemon(exePath string, args []string) error {
	return nil
}

func openBrowser(target string) {
	if target == "" {
		return
	}
	_, _, _ = procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(u16("open"))),
		uintptr(unsafe.Pointer(u16(target))),
		0, 0, swShow,
	)
}

type pointW struct {
	x, y int32
}

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             syscall.Handle
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            syscall.Handle
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         [16]byte
	hBalloonIcon     syscall.Handle
}

const (
	wmApp          = 0x8000
	wmTrayCallback = wmApp + 1
	wmLButtonUp    = 0x0202
	wmLButtonDbl   = 0x0203
	wmRButtonUp    = 0x0205
	nimAdd         = 0x00000000
	nimDelete      = 0x00000002
	nifMessage     = 0x00000001
	nifIcon        = 0x00000002
	nifTip         = 0x00000004
	idiApplication = 32512
	mfString       = 0x00000000
	mfSeparator    = 0x00000800
	tpmRightAlign  = 0x0008
	tpmBottomAlign = 0x0020
	idTrayOpen     = 301
	idTrayRestore  = 303
	idTrayExit     = 302
)

var (
	trayDashPath string
	trayStopFn   func()
)

func startTrayIcon(nodeID, dashPath string, stopFn func()) {
	trayDashPath = dashPath
	trayStopFn = stopFn
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hInst, _, _ := procGetModuleHandleW.Call(0)
		icon, _, _ := procLoadIconW.Call(0, idiApplication)
		className := u16("SynthosTrayWindow")

		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   syscall.NewCallback(trayWndProc),
			hInstance:     syscall.Handle(hInst),
			lpszClassName: className,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

		hwnd, _, _ := procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(className)),
			uintptr(unsafe.Pointer(u16("SYNTHOS Collective™ Node"))),
			0, 0, 0, 0, 0,
			0, 0, hInst, 0,
		)
		if hwnd == 0 {
			return
		}

		var nid notifyIconDataW
		nid.cbSize = uint32(unsafe.Sizeof(nid))
		nid.hWnd = syscall.Handle(hwnd)
		nid.uID = 1
		nid.uFlags = nifMessage | nifIcon | nifTip
		nid.uCallbackMessage = wmTrayCallback
		nid.hIcon = syscall.Handle(icon)
		tip := fmt.Sprintf("SYNTHOS Collective™ Node (%s) — Running", nodeID)
		if tipU16, err := syscall.UTF16FromString(tip); err == nil {
			copy(nid.szTip[:len(nid.szTip)-1], tipU16)
		}
		procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
		defer procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))

		var m msgW
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()
}

func trayWndProc(hwnd syscall.Handle, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmTrayCallback:
		switch uint32(lParam & 0xffff) {
		case wmLButtonUp, wmLButtonDbl:
			if trayDashPath != "" {
				openBrowser(trayDashPath)
			}
		case wmRButtonUp:
			menu, _, _ := procCreatePopupMenu.Call()
			if menu != 0 {
				procAppendMenuW.Call(menu, mfString, idTrayOpen, uintptr(unsafe.Pointer(u16("Open Node Status"))))
				procAppendMenuW.Call(menu, mfString, idTrayRestore, uintptr(unsafe.Pointer(u16("Restore Wallet from 12 Words"))))
				procAppendMenuW.Call(menu, mfSeparator, 0, 0)
				procAppendMenuW.Call(menu, mfString, idTrayExit, uintptr(unsafe.Pointer(u16("Exit Node"))))
				var pt pointW
				procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
				procSetForegroundWindow.Call(uintptr(hwnd))
				procTrackPopupMenu.Call(menu, tpmRightAlign|tpmBottomAlign, uintptr(pt.x), uintptr(pt.y), 0, uintptr(hwnd), 0)
				procDestroyMenu.Call(menu)
			}
		}
		return 0
	case wmCommand:
		switch uint16(wParam & 0xffff) {
		case idTrayOpen:
			if trayDashPath != "" {
				openBrowser(trayDashPath)
			}
		case idTrayRestore:
			go openRestoreWalletDialog()
		case idTrayExit:
			if trayStopFn != nil {
				trayStopFn()
			}
			procDestroyWindow.Call(uintptr(hwnd))
		}
		return 0
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return ret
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
		220, 140, 560, 480,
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
	if err := createFirstRunEncryptedWallet(setupWalletPass); err != nil {
		procMessageBoxW.Call(0, uintptr(unsafe.Pointer(u16("Wallet setup failed: "+err.Error()))), uintptr(unsafe.Pointer(u16("SYNTHOS Collective™ Node"))), mbOK|mbIconError)
		return false
	}
	setupWalletPass = ""
	return true
}

func getWindowText(hwnd syscall.Handle) string {
	length, _, _ := procGetWindowTextLengthW.Call(uintptr(hwnd))
	if length == 0 {
		return ""
	}
	buf := make([]uint16, length+1)
	procGetWindowTextW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&buf[0])), length+1)
	return syscall.UTF16ToString(buf)
}

func createFirstRunEncryptedWallet(password string) error {
	if cliPayoutAddress != "" {
		return nil
	}
	if body, err := os.ReadFile(keyPath()); err == nil {
		var existing nodeKey
		if json.Unmarshal(body, &existing) == nil && existing.PayoutAddress != "" {
			return nil
		}
	}
	mnemonic, err := wallet.NewMnemonic(12)
	if err != nil {
		return err
	}
	w, err := wallet.FromMnemonic(mnemonic, "")
	if err != nil {
		return err
	}
	addr, err := w.Address()
	if err != nil {
		return err
	}
	keystorePath := filepath.Join(appDir(), "wallet.keystore.json")
	if err := w.SaveKeystore(keystorePath, password); err != nil {
		return err
	}
	cliPayoutAddress = string(addr)

	words := strings.Fields(mnemonic)
	var popup strings.Builder
	popup.WriteString("Your SYNTHOS Collective™ Wallet Is Ready!\r\n\r\n")
	popup.WriteString("Public Wallet Address (safe to share):\r\n")
	popup.WriteString(cliPayoutAddress + "\r\n\r\n")
	popup.WriteString("Encrypted Keystore Saved:\r\n")
	popup.WriteString(keystorePath + "\r\n\r\n")
	popup.WriteString("WRITE THESE 12 SECRET WORDS ON PAPER & PUT IT SOMEWHERE SAFE:\r\n")
	for i, word := range words {
		popup.WriteString(fmt.Sprintf("%2d. %s\r\n", i+1, word))
	}
	popup.WriteString("\r\nShown ONCE on screen only (never saved in plain text on disk).\r\n")
	popup.WriteString("NEVER share these 12 words with anyone!\r\n")
	popup.WriteString("Never type your 12 words into any website or email, including this one. Only enter them in the SYNTHOS node app on your own computer.")
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(u16(popup.String()))), uintptr(unsafe.Pointer(u16("SYNTHOS Collective™ — Save Your 12 Words"))), mbOK|mbIconInfo)
	return nil
}

func setupWndProc(hwnd syscall.Handle, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmCreate:
		font, _, _ := procGetStockObject.Call(defaultGuiFont)
		hInst, _, _ := procGetModuleHandleW.Call(0)

		desc := "SYNTHOS Collective™ Proof-of-Uptime Node (v1.3.0)\r\n\r\n" +
			"What this application does:\r\n" +
			"  • Runs in user space with NO open inbound network ports.\r\n" +
			"  • Creates a local Ed25519 node key & encrypted SYN wallet in %AppData%\\SynthosCollective.\r\n" +
			"  • Sends signed uptime heartbeats every 15 seconds and validates block proposals.\r\n" +
			"  • Keeps your computer awake (while allowing the screen to sleep) so proving continues.\r\n" +
			"  • Shows a system tray icon while running so you can check status or exit anytime.\r\n\r\n" +
			"Installation & Uninstall:\r\n" +
			"  • Installs to %LocalAppData%\\SynthosCollective\\Node\\silentnode.exe\r\n" +
			"  • Adds a standard entry in Windows Settings > Apps > Installed apps.\r\n" +
			"  • You can uninstall anytime via Windows Settings or `silentnode.exe --uninstall`."

		lbl, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("STATIC"))), uintptr(unsafe.Pointer(u16(desc))),
			wsChild|wsVisible|ssLeft, 24, 18, 496, 200, uintptr(hwnd), 0, hInst, 0)
		procSendMessageW.Call(lbl, wmSetFont, font, 1)

		passLbl, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("STATIC"))), uintptr(unsafe.Pointer(u16("Create Wallet Password (at least 12 characters):"))),
			wsChild|wsVisible|ssLeft, 24, 228, 496, 20, uintptr(hwnd), 0, hInst, 0)
		procSendMessageW.Call(passLbl, wmSetFont, font, 1)

		passEdit, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("EDIT"))), uintptr(unsafe.Pointer(u16(""))),
			wsChild|wsVisible|wsTabStop|wsBorder|esPassword|esAutoHScroll, 24, 250, 496, 26, uintptr(hwnd), idEditWalletPass, hInst, 0)
		hwndSetupPassEdit = syscall.Handle(passEdit)
		procSendMessageW.Call(passEdit, wmSetFont, font, 1)

		chk, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("BUTTON"))), uintptr(unsafe.Pointer(u16("Start automatically when I sign in to Windows (HKCU Run)"))),
			wsChild|wsVisible|wsTabStop|bsAutoCheckBox, 24, 290, 496, 24, uintptr(hwnd), idChkAutoStart, hInst, 0)
		hwndSetupCheckbox = syscall.Handle(chk)
		procSendMessageW.Call(chk, wmSetFont, font, 1)
		procSendMessageW.Call(chk, bmSetCheck, bstChecked, 0)

		bRestore, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("BUTTON"))), uintptr(unsafe.Pointer(u16("Restore Wallet"))),
			wsChild|wsVisible|wsTabStop|bsPushButton, 24, 340, 140, 34, uintptr(hwnd), idBtnRestore, hInst, 0)
		procSendMessageW.Call(bRestore, wmSetFont, font, 1)

		bAgree, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("BUTTON"))), uintptr(unsafe.Pointer(u16("I Agree & Create Wallet"))),
			wsChild|wsVisible|wsTabStop|bsDefPushButton, 235, 340, 170, 34, uintptr(hwnd), idBtnAgree, hInst, 0)
		procSendMessageW.Call(bAgree, wmSetFont, font, 1)

		bCancel, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("BUTTON"))), uintptr(unsafe.Pointer(u16("Cancel"))),
			wsChild|wsVisible|wsTabStop|bsPushButton, 415, 340, 105, 34, uintptr(hwnd), idBtnCancel, hInst, 0)
		procSendMessageW.Call(bCancel, wmSetFont, font, 1)
		return 0

	case wmCommand:
		switch uint16(wParam & 0xffff) {
		case idBtnRestore:
			openRestoreWalletDialog()
			return 0
		case idBtnAgree:
			pass := strings.TrimSpace(getWindowText(hwndSetupPassEdit))
			if len(pass) < 12 {
				procMessageBoxW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(u16("Please enter a wallet password that is at least 12 characters long."))), uintptr(unsafe.Pointer(u16("SYNTHOS Collective™ Wallet"))), mbOK|mbIconError)
				return 0
			}
			checked, _, _ := procSendMessageW.Call(uintptr(hwndSetupCheckbox), bmGetCheck, 0, 0)
			setupAutoStart = checked == bstChecked
			setupWalletPass = pass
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

func openRestoreWalletDialog() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	restoreDoneAddr = ""
	hInst, _, _ := procGetModuleHandleW.Call(0)
	cursor, _, _ := procLoadCursorW.Call(0, idcArrow)
	className := u16("SynthosRestoreWalletWindow")

	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   syscall.NewCallback(restoreWndProc),
		hInstance:     syscall.Handle(hInst),
		hCursor:       syscall.Handle(cursor),
		hbrBackground: syscall.Handle(colorWindow + 1),
		lpszClassName: className,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	h, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(u16("SYNTHOS Collective™ — Restore Wallet from 12 Words"))),
		wsOverlappedWindow&^0x00040000&^0x00010000,
		260, 180, 520, 340,
		0, 0, hInst, 0,
	)
	if h == 0 {
		return
	}
	procShowWindow.Call(h, swShow)
	procUpdateWindow.Call(h)

	var m msgW
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), h, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		if restoreDoneAddr != "" {
			break
		}
	}
}

func restoreWndProc(hwnd syscall.Handle, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmCreate:
		font, _, _ := procGetStockObject.Call(defaultGuiFont)
		hInst, _, _ := procGetModuleHandleW.Call(0)

		warn := "Never type your 12 words into any website or email, including this one. Only enter them in the SYNTHOS node app on your own computer."
		lblW, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("STATIC"))), uintptr(unsafe.Pointer(u16(warn))),
			wsChild|wsVisible|ssLeft, 20, 14, 464, 34, uintptr(hwnd), 0, hInst, 0)
		procSendMessageW.Call(lblW, wmSetFont, font, 1)

		lbl1, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("STATIC"))), uintptr(unsafe.Pointer(u16("Enter your 12 recovery words (separated by spaces):"))),
			wsChild|wsVisible|ssLeft, 20, 56, 464, 20, uintptr(hwnd), 0, hInst, 0)
		procSendMessageW.Call(lbl1, wmSetFont, font, 1)

		edit1, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("EDIT"))), uintptr(unsafe.Pointer(u16(""))),
			wsChild|wsVisible|wsTabStop|wsBorder|esMultiline|esAutoVScroll, 20, 78, 464, 72, uintptr(hwnd), idEditPhrase, hInst, 0)
		hwndRestPhrase = syscall.Handle(edit1)
		procSendMessageW.Call(edit1, wmSetFont, font, 1)

		lbl2, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("STATIC"))), uintptr(unsafe.Pointer(u16("New Wallet Password (at least 12 characters):"))),
			wsChild|wsVisible|ssLeft, 20, 162, 464, 20, uintptr(hwnd), 0, hInst, 0)
		procSendMessageW.Call(lbl2, wmSetFont, font, 1)

		edit2, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("EDIT"))), uintptr(unsafe.Pointer(u16(""))),
			wsChild|wsVisible|wsTabStop|wsBorder|esPassword|esAutoHScroll, 20, 184, 464, 26, uintptr(hwnd), idEditNewPass, hInst, 0)
		hwndRestPass = syscall.Handle(edit2)
		procSendMessageW.Call(edit2, wmSetFont, font, 1)

		bOk, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("BUTTON"))), uintptr(unsafe.Pointer(u16("Restore Wallet"))),
			wsChild|wsVisible|wsTabStop|bsDefPushButton, 224, 232, 145, 34, uintptr(hwnd), idBtnDoRestore, hInst, 0)
		procSendMessageW.Call(bOk, wmSetFont, font, 1)

		bCancel, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("BUTTON"))), uintptr(unsafe.Pointer(u16("Cancel"))),
			wsChild|wsVisible|wsTabStop|bsPushButton, 380, 232, 104, 34, uintptr(hwnd), idBtnCancelRest, hInst, 0)
		procSendMessageW.Call(bCancel, wmSetFont, font, 1)
		return 0

	case wmCommand:
		switch uint16(wParam & 0xffff) {
		case idBtnDoRestore:
			phrase := getWindowText(hwndRestPhrase)
			pass := getWindowText(hwndRestPass)
			keystorePath := filepath.Join(appDir(), "wallet.keystore.json")
			addr, err := restoreWalletFromMnemonic(phrase, pass, keystorePath, keyPath())
			if err != nil {
				procMessageBoxW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(u16("Restore failed: "+err.Error()))), uintptr(unsafe.Pointer(u16("SYNTHOS Collective™ Wallet"))), mbOK|mbIconError)
				return 0
			}
			cliPayoutAddress = addr
			restoreDoneAddr = addr
			msg := fmt.Sprintf("Wallet restored with your new password!\r\n\r\nPublic Address:\r\n%s\r\n\r\nEncrypted Keystore:\r\n%s", addr, keystorePath)
			procMessageBoxW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(u16(msg))), uintptr(unsafe.Pointer(u16("SYNTHOS Collective™ Wallet Restored"))), mbOK|mbIconInfo)
			procDestroyWindow.Call(uintptr(hwnd))
		case idBtnCancelRest:
			procDestroyWindow.Call(uintptr(hwnd))
		}
		return 0

	case wmClose:
		procDestroyWindow.Call(uintptr(hwnd))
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
