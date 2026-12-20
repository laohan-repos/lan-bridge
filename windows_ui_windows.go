package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

var (
	user32            = syscall.NewLazyDLL("user32.dll")
	kernel32          = syscall.NewLazyDLL("kernel32.dll")
	gdi32             = syscall.NewLazyDLL("gdi32.dll")
	shell32           = syscall.NewLazyDLL("shell32.dll")
	ole32             = syscall.NewLazyDLL("ole32.dll")
	procCreateWindow  = user32.NewProc("CreateWindowExW")
	procDefWindow     = user32.NewProc("DefWindowProcW")
	procSend          = user32.NewProc("SendMessageW")
	procPost          = user32.NewProc("PostMessageW")
	procGetText       = user32.NewProc("GetWindowTextW")
	procGetTextLength = user32.NewProc("GetWindowTextLengthW")
	procSetText       = user32.NewProc("SetWindowTextW")
	procEnable        = user32.NewProc("EnableWindow")
	procShow          = user32.NewProc("ShowWindow")
	procMove          = user32.NewProc("MoveWindow")
	procFocus         = user32.NewProc("SetFocus")
	procDestroy       = user32.NewProc("DestroyWindow")
	procMessageBox    = user32.NewProc("MessageBoxW")
	rootClass         = utf16("LanSyncDesktopWindow")
	editorClass       = utf16("LanSyncDesktopEditor")
	rootWindow        *desktopWindow
	currentDialog     *desktopDialog
)

const (
	wmDestroy = 0x0002
	wmSize    = 0x0005
	wmClose   = 0x0010
	wmMinMax  = 0x0024
	wmSetFont = 0x0030
	wmCommand = 0x0111
	wmTimer   = 0x0113
	wmCopy    = 0x0301
	wmResult  = 0x8001

	wsChild            = 0x40000000
	wsVisible          = 0x10000000
	wsTabStop          = 0x00010000
	wsVScroll          = 0x00200000
	wsClipChildren     = 0x02000000
	wsCaption          = 0x00c00000
	wsSysMenu          = 0x00080000
	wsPopup            = 0x80000000
	wsOverlappedWindow = 0x00cf0000
	wsExClientEdge     = 0x00000200
	wsExControlParent  = 0x00010000
	wsExModalFrame     = 0x00000001

	lbAddString     = 0x0180
	lbReset         = 0x0184
	lbSetSelection  = 0x0186
	lbGetSelection  = 0x0188
	lbSetItemHeight = 0x01a0
	cbAddString     = 0x0143
	cbGetSelection  = 0x0147
	cbSetSelection  = 0x014e
	emSetSelection  = 0x00b1

	idCopy = 101 + iota
	idScan
	idAddDevice
	idEditDevice
	idRemoveDevice
	idAddFolder
	idOpenFolder
	idVersions
	idPause
	idRemoveFolder
	idAccept
	idFolderList
	idDeviceList
	idInviteList
	idManualDevice
)

type point struct{ X, Y int32 }
type rect struct{ Left, Top, Right, Bottom int32 }
type limits struct{ Reserved, MaxSize, MaxPosition, MinTrack, MaxTrack point }

type windowClass struct {
	Size, Style                        uint32
	Proc                               uintptr
	ClassExtra, WindowExtra            int32
	Instance, Icon, Cursor, Background uintptr
	MenuName, ClassName                *uint16
	SmallIcon                          uintptr
}

type winMessage struct {
	Window         uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	Position       point
	Private        uint32
}

type windowFont struct {
	Normal, Title uintptr
}

type mainControls struct {
	Title, LocalName, IP, Code, Copy, Scan            uintptr
	FoldersHeading, Folders, Path, FolderProgress     uintptr
	Open, Versions, Pause, RemoveFolder, AddFolder    uintptr
	DevicesHeading, Devices, DeviceAddress            uintptr
	AddDevice, EditDevice, RemoveDevice, ManualDevice uintptr
	InvitesHeading, Invites, Accept, Status           uintptr
}

type desktopResult struct {
	snapshot *syncView
	err      error
	message  string
	reply    func(error)
}

type desktopCommand struct {
	operation, message string
	input              form
	reply              func(error)
}

type desktopWindow struct {
	hwnd, instance                     uintptr
	dpi                                int
	font                               windowFont
	ui                                 mainControls
	state                              *syncView
	service                            *syncService
	context                            context.Context
	results                            chan desktopResult
	busy                               bool
	pending                            []desktopCommand
	folderRows, deviceRows, inviteRows []string
}

func main() {
	runtime.LockOSThread()
	if err := user32.NewProc("SetProcessDPIAware").Find(); err == nil {
		user32.NewProc("SetProcessDPIAware").Call()
	}
	ole32.NewProc("OleInitialize").Call(0)
	defer ole32.NewProc("OleUninitialize").Call()
	if err := runDesktop(); err != nil {
		showMessage(0, "局域同步无法启动", err.Error(), 0x10)
		os.Exit(1)
	}
}

func runDesktop() error {
	config, err := readSettings()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service, closeService, err := newService(ctx, config)
	if err != nil {
		return err
	}
	defer closeService()
	instance, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
	w := &desktopWindow{instance: instance, dpi: 96, context: ctx, service: service, results: make(chan desktopResult, 1)}
	rootWindow = w
	if err := registerClass(rootClass, syscall.NewCallback(mainWindowProc), instance); err != nil {
		return err
	}
	if err := registerClass(editorClass, syscall.NewCallback(editorWindowProc), instance); err != nil {
		return err
	}
	w.hwnd, _, err = procCreateWindow.Call(0, ptr(rootClass), ptr(utf16("局域同步")), wsOverlappedWindow|wsClipChildren,
		0x80000000, 0x80000000, 920, 660, 0, 0, instance, 0)
	if w.hwnd == 0 {
		return fmt.Errorf("无法创建桌面窗口: %w", err)
	}
	if getDPI := user32.NewProc("GetDpiForWindow"); getDPI.Find() == nil {
		dpi, _, _ := getDPI.Call(w.hwnd)
		if dpi != 0 {
			w.dpi = int(dpi)
		}
	}
	w.font = windowFont{winFont(w.scale(15), 400), winFont(w.scale(26), 650)}
	defer gdi32.NewProc("DeleteObject").Call(w.font.Normal)
	defer gdi32.NewProc("DeleteObject").Call(w.font.Title)
	if err := w.createControls(); err != nil {
		return err
	}
	user32.NewProc("SetWindowPos").Call(w.hwnd, 0, 0, 0, uintptr(w.scale(940)), uintptr(w.scale(675)), 0x0006)
	w.layout()
	w.updateButtons()
	procShow.Call(w.hwnd, 5)
	user32.NewProc("SetTimer").Call(w.hwnd, 1, 2500, 0)
	w.schedule("state", form{}, "", nil)
	var message winMessage
	for {
		result, _, err := user32.NewProc("GetMessageW").Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0)
		if int32(result) < 0 {
			return err
		}
		if result == 0 {
			break
		}
		if currentDialog != nil {
			handled, _, _ := user32.NewProc("IsDialogMessageW").Call(currentDialog.hwnd, uintptr(unsafe.Pointer(&message)))
			if handled != 0 {
				continue
			}
		} else {
			handled, _, _ := user32.NewProc("IsDialogMessageW").Call(w.hwnd, uintptr(unsafe.Pointer(&message)))
			if handled != 0 {
				continue
			}
		}
		user32.NewProc("TranslateMessage").Call(uintptr(unsafe.Pointer(&message)))
		user32.NewProc("DispatchMessageW").Call(uintptr(unsafe.Pointer(&message)))
	}
	cancel()
	return nil
}

func mainWindowProc(hwnd, message, wParam, lParam uintptr) uintptr {
	w := rootWindow
	if w == nil {
		return defaultWindow(hwnd, message, wParam, lParam)
	}
	switch message {
	case wmSize:
		if w.ui.Title != 0 {
			w.layout()
		}
	case wmMinMax:
		// lParam points to a MINMAXINFO owned by Windows for this message.
		size := (*limits)(unsafe.Pointer(lParam))
		size.MinTrack = point{int32(w.scale(740)), int32(w.scale(620))}
		return 0
	case wmTimer:
		w.schedule("state", form{}, "", nil)
		return 0
	case wmResult:
		w.apply(<-w.results)
		return 0
	case wmCommand:
		w.command(uint16(wParam), uint16(wParam>>16))
		return 0
	case wmDestroy:
		user32.NewProc("KillTimer").Call(hwnd, 1)
		user32.NewProc("PostQuitMessage").Call(0)
		return 0
	}
	return defaultWindow(hwnd, message, wParam, lParam)
}

func registerClass(name *uint16, callback, instance uintptr) error {
	cursor, _, _ := user32.NewProc("LoadCursorW").Call(0, 32512)
	icon, _, _ := user32.NewProc("LoadIconW").Call(instance, 1)
	class := windowClass{Proc: callback, Instance: instance, Cursor: cursor, Background: 6, ClassName: name, Icon: icon, SmallIcon: icon}
	class.Size = uint32(unsafe.Sizeof(class))
	ok, _, err := user32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&class)))
	if ok == 0 {
		return fmt.Errorf("无法注册桌面窗口: %w", err)
	}
	return nil
}

func utf16(text string) *uint16 {
	return syscall.StringToUTF16Ptr(strings.ReplaceAll(text, "\x00", ""))
}

func ptr(value *uint16) uintptr { return uintptr(unsafe.Pointer(value)) }

func defaultWindow(hwnd, message, wParam, lParam uintptr) uintptr {
	result, _, _ := procDefWindow.Call(hwnd, message, wParam, lParam)
	return result
}

func winFont(height int, weight uintptr) uintptr {
	font, _, _ := gdi32.NewProc("CreateFontW").Call(uintptr(-height), 0, 0, 0, weight,
		0, 0, 0, 1, 0, 0, 5, 0, ptr(utf16("Segoe UI")))
	return font
}

func showMessage(owner uintptr, title, content string, style uintptr) uintptr {
	answer, _, _ := procMessageBox.Call(owner, ptr(utf16(content)), ptr(utf16(title)), style)
	return answer
}

func send(hwnd uintptr, message uint32, wParam, lParam uintptr) uintptr {
	value, _, _ := procSend.Call(hwnd, uintptr(message), wParam, lParam)
	return value
}

func sendText(hwnd uintptr, message uint32, value string) {
	text := utf16(value)
	send(hwnd, message, 0, ptr(text))
	runtime.KeepAlive(text)
}

func setText(control uintptr, value string) { procSetText.Call(control, ptr(utf16(value))) }

func textOf(control uintptr) string {
	length, _, _ := procGetTextLength.Call(control)
	buffer := make([]uint16, length+1)
	procGetText.Call(control, ptr(&buffer[0]), length+1)
	return syscall.UTF16ToString(buffer)
}

func enable(hwnd uintptr, enabled bool) {
	if enabled {
		procEnable.Call(hwnd, 1)
	} else {
		procEnable.Call(hwnd, 0)
	}
}

func move(hwnd uintptr, x, y, width, height int) {
	procMove.Call(hwnd, uintptr(x), uintptr(y), uintptr(max(0, width)), uintptr(max(0, height)), 1)
}

func child(parent, instance, font uintptr, class, value string, style, edges uintptr, id uint16) uintptr {
	control, _, _ := procCreateWindow.Call(edges, ptr(utf16(class)), ptr(utf16(value)),
		wsChild|wsVisible|style, 0, 0, 1, 1, parent, uintptr(id), instance, 0)
	if control != 0 && font != 0 {
		send(control, wmSetFont, font, 1)
	}
	return control
}

func listbox(parent, instance, font uintptr, id uint16) uintptr {
	return child(parent, instance, font, "LISTBOX", "", wsTabStop|wsVScroll|0x101, wsExClientEdge, id)
}

func (w *desktopWindow) createControls() error {
	label := func(value string) uintptr { return child(w.hwnd, w.instance, w.font.Normal, "STATIC", value, 0, 0, 0) }
	button := func(title string, id uint16) uintptr {
		return child(w.hwnd, w.instance, w.font.Normal, "BUTTON", title, wsTabStop, 0, id)
	}
	w.ui = mainControls{
		Title:     child(w.hwnd, w.instance, w.font.Title, "STATIC", "同步工作台", 0, 0, 0),
		LocalName: label("本机设备"), IP: label("正在读取连接信息…"),
		Code: child(w.hwnd, w.instance, w.font.Normal, "EDIT", "", wsTabStop|0x880, wsExClientEdge, 0),
		Copy: button("复制设备码", idCopy), Scan: button("立即扫描", idScan),
		FoldersHeading: label("同步文件夹"), AddFolder: button("添加文件夹", idAddFolder),
		Folders: listbox(w.hwnd, w.instance, w.font.Normal, idFolderList), Path: label(""),
		FolderProgress: label("添加设备后可开始同步"),
		Open:           button("打开", idOpenFolder), Versions: button("历史版本", idVersions),
		Pause: button("暂停", idPause), RemoveFolder: button("停止同步", idRemoveFolder),
		DevicesHeading: label("连接的设备"), AddDevice: button("密码配对", idAddDevice),
		Devices: listbox(w.hwnd, w.instance, w.font.Normal, idDeviceList), DeviceAddress: label(""),
		EditDevice: button("编辑", idEditDevice), RemoveDevice: button("移除", idRemoveDevice),
		ManualDevice:   button("手动添加", idManualDevice),
		InvitesHeading: label("待接收的文件夹"),
		Invites:        listbox(w.hwnd, w.instance, w.font.Normal, idInviteList),
		Accept:         button("选择位置并接收", idAccept), Status: label("正在读取同步状态…"),
	}
	procShow.Call(w.ui.Code, 0)
	for _, list := range []uintptr{w.ui.Folders, w.ui.Devices, w.ui.Invites} {
		if list == 0 {
			return fmt.Errorf("无法创建同步列表")
		}
		send(list, lbSetItemHeight, 0, uintptr(w.scale(24)))
	}
	return nil
}

func (w *desktopWindow) scale(v int) int { return (v*w.dpi + 48) / 96 }

func (w *desktopWindow) layout() {
	var client rect
	user32.NewProc("GetClientRect").Call(w.hwnd, uintptr(unsafe.Pointer(&client)))
	width, height := int(client.Right)*96/w.dpi, int(client.Bottom)*96/w.dpi
	position := func(hwnd uintptr, x, y, width, height int) {
		move(hwnd, w.scale(x), w.scale(y), w.scale(width), w.scale(height))
	}
	ui := w.ui
	margin := 23
	usable := width - 2*margin
	leftWidth := (usable - 18) * 61 / 100
	right := margin + leftWidth + 18
	rightWidth := width - margin - right
	position(ui.Title, margin, 17, usable-140, 35)
	position(ui.Scan, width-margin-102, 20, 102, 30)
	position(ui.LocalName, margin, 64, usable, 20)
	position(ui.Copy, width-margin-101, 88, 101, 29)
	position(ui.IP, margin, 93, usable-110, 21)

	position(ui.FoldersHeading, margin, 160, leftWidth-106, 23)
	position(ui.AddFolder, margin+leftWidth-100, 155, 100, 29)
	position(ui.DevicesHeading, right, 160, rightWidth-106, 23)
	position(ui.AddDevice, right+rightWidth-94, 155, 94, 29)

	buttonY := max(362, height-160)
	listHeight := buttonY - 245
	position(ui.Folders, margin, 193, leftWidth, listHeight+44)
	position(ui.Devices, right, 193, rightWidth, listHeight+44)
	position(ui.Path, margin, buttonY-5, leftWidth, 20)
	position(ui.FolderProgress, margin, buttonY+16, leftWidth, 19)
	position(ui.DeviceAddress, right, buttonY-5, rightWidth, 20)
	for i, control := range []uintptr{ui.Open, ui.Versions, ui.Pause, ui.RemoveFolder} {
		position(control, margin+i*83, buttonY+40, 78, 27)
	}
	position(ui.EditDevice, right, buttonY+40, 75, 27)
	position(ui.RemoveDevice, right+82, buttonY+40, 75, 27)
	position(ui.ManualDevice, right+164, buttonY+40, 75, 27)

	inviteY := buttonY + 76
	position(ui.InvitesHeading, margin, inviteY, usable, 19)
	position(ui.Invites, margin, inviteY+21, usable-138, 35)
	position(ui.Accept, width-margin-132, inviteY+22, 132, 30)
	position(ui.Status, margin, height-21, usable, 19)
}

func selection(list uintptr) int { return int(int32(send(list, lbGetSelection, 0, 0))) }

func setRows(list uintptr, cache *[]string, rows []string, selected int) {
	if strings.Join(*cache, "\n") != strings.Join(rows, "\n") {
		send(list, lbReset, 0, 0)
		for _, row := range rows {
			sendText(list, lbAddString, row)
		}
		*cache = rows
		send(list, lbSetSelection, uintptr(selected), 0)
	}
}

func folderStatus(f folderView) string {
	switch {
	case f.Paused:
		return "已暂停"
	case f.Error != "" || f.State == "error":
		return "同步异常"
	case f.State == "scanning":
		return "扫描中"
	case f.Progress < 100 || f.State == "syncing":
		return fmt.Sprintf("正在接收  %.0f%%", f.Progress)
	}
	switch f.RemoteState {
	case "offline":
		return "等待设备上线"
	case "notSharing":
		return "等待对方接收"
	case "paused":
		return "对方已暂停"
	case "unshared":
		return "未共享"
	case "valid":
		if f.RemotePercent < 100 {
			return fmt.Sprintf("对方正在接收  %.0f%%", f.RemotePercent)
		}
		if f.State == "idle" {
			return "已同步"
		}
	}
	return "检查中"
}

func (w *desktopWindow) render(next *syncView) {
	if next == nil {
		return
	}
	selectedFolder, selectedDevice, selectedInvite := w.selectedFolder(), w.selectedDevice(), w.selectedInvite()
	w.state = next
	if textOf(w.ui.Code) != next.ID {
		setText(w.ui.Code, next.ID)
	}
	setText(w.ui.LocalName, "本机设备   "+next.Hostname)
	var addresses []string
	for _, ip := range next.Addresses {
		addresses = append(addresses, fmt.Sprintf("%s:%d", ip, next.Port))
	}
	setText(w.ui.IP, "局域网地址   "+strings.Join(addresses, "   ·   "))

	folderRows := make([]string, 0, len(next.Folders))
	folderIndex := 0
	for i, f := range next.Folders {
		folderRows = append(folderRows, f.Label+"   ·   "+folderStatus(f))
		if selectedFolder != nil && selectedFolder.ID == f.ID {
			folderIndex = i
		}
	}
	setRows(w.ui.Folders, &w.folderRows, folderRows, folderIndex)
	deviceRows := make([]string, 0, len(next.Devices))
	deviceIndex := 0
	for i, peer := range next.Devices {
		status := "未连接"
		if peer.Connected {
			status = "已连接"
		}
		deviceRows = append(deviceRows, peer.Name+"   ·   "+status)
		if selectedDevice != nil && selectedDevice.ID == peer.ID {
			deviceIndex = i
		}
	}
	setRows(w.ui.Devices, &w.deviceRows, deviceRows, deviceIndex)
	inviteRows := make([]string, 0, len(next.Invites))
	inviteIndex := 0
	for i, invite := range next.Invites {
		label := invite.Label
		if label == "" {
			label = "共享文件夹"
		}
		inviteRows = append(inviteRows, label)
		if selectedInvite != nil && selectedInvite.ID == invite.ID && selectedInvite.Device == invite.Device {
			inviteIndex = i
		}
	}
	setRows(w.ui.Invites, &w.inviteRows, inviteRows, inviteIndex)
	if next.ListenError != "" {
		setText(w.ui.Status, "局域网监听遇到问题："+next.ListenError)
	}
	w.updateButtons()
	if currentDialog != nil {
		currentDialog.updatePair(next.Pairing)
	}
}

func (w *desktopWindow) selectedFolder() *folderView {
	index := selection(w.ui.Folders)
	if w.state == nil || index < 0 || index >= len(w.state.Folders) {
		return nil
	}
	return &w.state.Folders[index]
}

func (w *desktopWindow) selectedDevice() *deviceView {
	index := selection(w.ui.Devices)
	if w.state == nil || index < 0 || index >= len(w.state.Devices) {
		return nil
	}
	return &w.state.Devices[index]
}

func (w *desktopWindow) selectedInvite() *invitation {
	index := selection(w.ui.Invites)
	if w.state == nil || index < 0 || index >= len(w.state.Invites) {
		return nil
	}
	return &w.state.Invites[index]
}

func (w *desktopWindow) updateButtons() {
	ui := w.ui
	folder, peer := w.selectedFolder(), w.selectedDevice()
	ready := w.state != nil
	enable(ui.Copy, ready)
	enable(ui.AddDevice, ready)
	enable(ui.ManualDevice, ready)
	enable(ui.AddFolder, ready && len(w.state.Devices) != 0)
	enable(ui.Scan, ready && len(w.state.Folders) != 0)
	enable(ui.Accept, w.selectedInvite() != nil)
	for _, button := range []uintptr{ui.Open, ui.Versions, ui.Pause, ui.RemoveFolder} {
		enable(button, folder != nil)
	}
	for _, button := range []uintptr{ui.EditDevice, ui.RemoveDevice} {
		enable(button, peer != nil)
	}
	if folder != nil {
		setText(ui.Path, folder.Path)
		status := fmt.Sprintf("%d 个文件  ·  %s", folder.Files, folderStatus(*folder))
		if folder.Error != "" {
			status = folder.Error
		}
		setText(ui.FolderProgress, status)
		if folder.Paused {
			setText(ui.Pause, "恢复")
		} else {
			setText(ui.Pause, "暂停")
		}
	} else {
		setText(ui.Path, "")
		setText(ui.FolderProgress, "请选择或添加同步文件夹")
	}
	if peer != nil {
		addr := peer.Address
		if addr == "" {
			addr = peer.ID
		}
		setText(ui.DeviceAddress, addr)
	} else {
		setText(ui.DeviceAddress, "两台电脑输入同一个配对密码")
	}
}

func (w *desktopWindow) schedule(operation string, input form, message string, reply func(error)) {
	if w.busy {
		if operation != "state" {
			w.pending = append(w.pending, desktopCommand{operation, message, input, reply})
		}
		return
	}
	w.busy = true
	go func() {
		result := desktopResult{message: message, reply: reply}
		if operation == "state" {
			result.snapshot, result.err = w.service.state(w.context)
		} else {
			result.err = w.service.perform(w.context, operation, input)
			if result.err == nil {
				result.snapshot, _ = w.service.state(w.context)
			}
		}
		select {
		case w.results <- result:
			procPost.Call(w.hwnd, wmResult, 0, 0)
		case <-w.context.Done():
		}
	}()
}

func (w *desktopWindow) apply(result desktopResult) {
	w.busy = false
	if result.err != nil && result.reply == nil {
		setText(w.ui.Status, result.err.Error())
	}
	if result.err == nil && (result.message != "" || textOf(w.ui.Status) == "正在读取同步状态…") {
		setText(w.ui.Status, result.message)
	}
	if result.snapshot != nil {
		w.render(result.snapshot)
	}
	if result.reply != nil {
		result.reply(result.err)
	}
	if len(w.pending) > 0 {
		next := w.pending[0]
		w.pending[0] = desktopCommand{}
		w.pending = w.pending[1:]
		w.schedule(next.operation, next.input, next.message, next.reply)
	}

}

func (w *desktopWindow) command(id, code uint16) {
	ui := w.ui
	folder, peer, invite := w.selectedFolder(), w.selectedDevice(), w.selectedInvite()
	switch id {
	case idFolderList, idDeviceList, idInviteList:
		if code == 1 || code == 2 {
			w.updateButtons()
		}
	case idCopy:
		send(ui.Code, emSetSelection, 0, ^uintptr(0))
		send(ui.Code, wmCopy, 0, 0)
		setText(ui.Status, "已复制本机设备码")
	case idScan:
		w.schedule("scan", form{}, "已完成本地扫描", nil)
	case idAddDevice:
		w.showEditor("pair/start", nil, nil)
	case idManualDevice:
		w.showEditor("device/save", nil, nil)
	case idEditDevice:
		if peer != nil {
			w.showEditor("device/save", peer, nil)
		}
	case idAddFolder:
		w.showEditor("folder/add", nil, nil)
	case idAccept:
		if invite != nil {
			w.showEditor("folder/accept", nil, invite)
		}
	case idRemoveDevice:
		if peer != nil && showMessage(w.hwnd, "移除设备", "已共享的文件夹会停止与此设备同步。", 0x34) == 6 {
			w.schedule("device/remove", form{ID: peer.ID}, "已移除设备", nil)
		}
	case idOpenFolder, idVersions, idPause, idRemoveFolder:
		if folder == nil {
			return
		}
		switch id {
		case idOpenFolder:
			w.schedule("folder/open", form{ID: folder.ID}, "", nil)
		case idVersions:
			w.schedule("folder/versions", form{ID: folder.ID}, "", nil)
		case idPause:
			w.schedule("folder/pause", form{ID: folder.ID, Paused: !folder.Paused}, "已更新同步状态", nil)
		case idRemoveFolder:
			if showMessage(w.hwnd, "停止同步", "两台电脑上的现有文件会保留。", 0x34) == 6 {
				w.schedule("folder/remove", form{ID: folder.ID}, "已停止同步", nil)
			}
		}
	}
}
