package main

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

const dialogBrowse = 301

type desktopDialog struct {
	hwnd, code, name, address, path, peerSelect, submit, feedback uintptr
	operation                                                     string
	owner                                                         *desktopWindow
	peers                                                         []deviceView
	invite                                                        *invitation
	password                                                      uintptr
	pairedSession                                                 string
	pairRequested                                                 bool
}

func (w *desktopWindow) showEditor(operation string, peer *deviceView, invite *invitation) {
	if currentDialog != nil || w.state == nil || (operation == "folder/add" && len(w.state.Devices) == 0) {
		return
	}
	var title string
	switch operation {
	case "pair/start":
		title = "密码配对"
	case "device/save":
		title = "添加设备"
		if peer != nil {
			title = "编辑设备"
		}
	case "folder/add":
		title = "添加同步文件夹"
	default:
		title = "接收文件夹"
	}
	d := &desktopDialog{owner: w, operation: operation, invite: invite, peers: append([]deviceView(nil), w.state.Devices...)}
	currentDialog = d
	width, height := w.scale(510), w.scale(332)
	if operation == "pair/start" {
		height = w.scale(220)
	}
	var parent rect
	user32.NewProc("GetWindowRect").Call(w.hwnd, uintptr(unsafe.Pointer(&parent)))
	x, y := (int(parent.Left)+int(parent.Right)-width)/2, (int(parent.Top)+int(parent.Bottom)-height)/2
	d.hwnd, _, _ = procCreateWindow.Call(wsExModalFrame|wsExControlParent, ptr(editorClass), ptr(utf16(title)),
		wsPopup|wsCaption|wsSysMenu, uintptr(x), uintptr(y), uintptr(width), uintptr(height), w.hwnd, 0, w.instance, 0)
	if d.hwnd == 0 {
		currentDialog = nil
		showMessage(w.hwnd, "局域同步", "无法打开设置窗口。", 0x10)
		return
	}
	control := func(class, value string, style, edges uintptr, id uint16, x, y, width, height int) uintptr {
		handle := child(d.hwnd, w.instance, w.font.Normal, class, value, style, edges, id)
		move(handle, w.scale(x), w.scale(y), w.scale(width), w.scale(height))
		return handle
	}
	label := func(value string, y int) { control("STATIC", value, 0, 0, 0, 18, y, 460, 20) }
	edit := func(value string, y, width int, readOnly bool) uintptr {
		style := uintptr(wsTabStop | 0x80)
		if readOnly {
			style |= 0x800
		}
		return control("EDIT", value, style, wsExClientEdge, 0, 18, y, width, 25)
	}
	if operation == "pair/start" {
		label("在两台电脑上输入同一个密码。", 18)
		label("配对密码（6 至 64 个字符）", 46)
		d.password = control("EDIT", "", wsTabStop|0xa0, wsExClientEdge, 0, 18, 68, 460, 27)
		send(d.password, 0x00c5, 128, 0)
	} else if operation == "device/save" {
		code, name, address := "", "", ""
		if peer != nil {
			code, name = peer.ID, peer.Name
			for _, option := range peer.Addresses {
				if strings.HasPrefix(option, "tcp://") {
					address = strings.TrimPrefix(option, "tcp://")
					break
				}
			}
		}
		label("对端设备码", 17)
		d.code = edit(code, 39, 460, peer != nil)
		label("设备名称", 75)
		d.name = edit(name, 97, 460, false)
		label("局域网地址（可选）", 133)
		d.address = edit(address, 155, 460, false)
		label("请在两台电脑上互相添加设备码。", 188)
	} else {
		if operation == "folder/add" {
			label("文件夹名称", 17)
			d.name = edit("", 39, 460, false)
			label("共享给", 74)
			d.peerSelect = control("COMBOBOX", "", wsTabStop|wsVScroll|0x0003, 0, 0, 18, 96, 460, 168)
			for _, item := range d.peers {
				sendText(d.peerSelect, cbAddString, item.Name)
			}
			send(d.peerSelect, cbSetSelection, 0, 0)
		} else if invite != nil {
			label("接收「"+invite.Label+"」", 35)
		}
		label("本机文件夹", 135)
		d.path = edit("", 157, 370, false)
		control("BUTTON", "浏览…", wsTabStop, 0, dialogBrowse, 398, 155, 80, 29)
		label("添加、修改和删除会双向同步。", 190)
	}
	feedbackY, buttonsY, submitText := 215, 254, "保存"
	if operation == "pair/start" {
		feedbackY, buttonsY, submitText = 103, 142, "开始配对"
	}
	d.feedback = control("STATIC", "", 0, 0, 0, 18, feedbackY, 460, 36)
	control("BUTTON", "取消", wsTabStop, 0, 2, 308, buttonsY, 80, 28)
	d.submit = control("BUTTON", submitText, wsTabStop|1, 0, 1, 398, buttonsY, 80, 28)
	enable(w.hwnd, false)
	procShow.Call(d.hwnd, 5)
	if d.password != 0 {
		procFocus.Call(d.password)
	} else if d.code != 0 && peer == nil {
		procFocus.Call(d.code)
	} else if d.name != 0 {
		procFocus.Call(d.name)
	} else {
		procFocus.Call(d.path)
	}
}

func editorWindowProc(hwnd, message, wParam, lParam uintptr) uintptr {
	d := currentDialog
	if d == nil {
		return defaultWindow(hwnd, message, wParam, lParam)
	}
	switch message {
	case wmCommand:
		switch uint16(wParam) {
		case 1:
			d.save()
		case 2:
			d.close()
		case dialogBrowse:
			path, err := browseFolder(d.hwnd)
			if err != nil {
				setText(d.feedback, err.Error())
			} else if path != "" {
				setText(d.path, path)
				setText(d.feedback, "")
			}
		}
		return 0
	case wmClose:
		d.close()
		return 0
	case wmDestroy:
		enable(d.owner.hwnd, true)
		currentDialog = nil
		user32.NewProc("SetActiveWindow").Call(d.owner.hwnd)
		return 0
	}
	return defaultWindow(hwnd, message, wParam, lParam)
}

func (d *desktopDialog) close() {
	if d.pairRequested {
		d.owner.schedule("pair/cancel", form{}, "已取消配对", nil)
	}
	procDestroy.Call(d.hwnd)
}

func (d *desktopDialog) updatePair(status pairStatus) {
	if !d.pairRequested || status.Session == "" || status.Session == d.pairedSession {
		return
	}
	setText(d.feedback, status.Message)
	switch status.Phase {
	case "paired":
		d.pairRequested = false
		setText(d.owner.ui.Status, status.Message)
		d.close()
	case "expired":
		d.pairRequested = false
		enable(d.submit, true)
		enable(d.password, true)
	}
}

func (d *desktopDialog) save() {
	var input form
	switch d.operation {
	case "pair/start":
		if d.pairRequested {
			return
		}
		d.pairedSession = d.owner.state.Pairing.Session
		d.pairRequested = true
		input = form{Password: textOf(d.password)}
		setText(d.password, "")
		enable(d.password, false)
	case "device/save":
		input = form{ID: textOf(d.code), Name: textOf(d.name), Address: textOf(d.address)}
	case "folder/add":
		index := int(int32(send(d.peerSelect, cbGetSelection, 0, 0)))
		if index < 0 || index >= len(d.peers) {
			setText(d.feedback, "请选择要共享的设备")
			return
		}
		input = form{Label: textOf(d.name), Path: textOf(d.path), Device: d.peers[index].ID}
	case "folder/accept":
		if d.invite == nil {
			return
		}
		input = form{ID: d.invite.ID, Path: textOf(d.path), Device: d.invite.Device}
	}
	enable(d.submit, false)
	setText(d.feedback, "")
	d.owner.schedule(d.operation, input, "已保存", func(err error) {
		if currentDialog != d {
			return
		}
		if err == nil {
			if d.operation == "pair/start" {
				d.updatePair(d.owner.state.Pairing)
				return
			}
			d.close()
			return
		}
		d.pairRequested = false
		if d.password != 0 {
			enable(d.password, true)
			procFocus.Call(d.password)
		}
		enable(d.submit, true)
		setText(d.feedback, err.Error())
	})
}

type browseInfo struct {
	Owner, Root        uintptr
	DisplayName, Title *uint16
	Flags              uint32
	Callback, Param    uintptr
	Image              int32
}

func browseFolder(owner uintptr) (string, error) {
	buffer := make([]uint16, 260)
	info := browseInfo{Owner: owner, DisplayName: &buffer[0], Title: utf16("选择要同步的本机文件夹"), Flags: 0x0051}
	item, _, _ := shell32.NewProc("SHBrowseForFolderW").Call(uintptr(unsafe.Pointer(&info)))
	if item == 0 {
		return "", nil
	}
	defer ole32.NewProc("CoTaskMemFree").Call(item)
	ok, _, _ := shell32.NewProc("SHGetPathFromIDListW").Call(item, ptr(&buffer[0]))
	if ok == 0 {
		return "", fmt.Errorf("无法读取所选目录。请直接输入本机文件夹的完整路径。")
	}
	return syscall.UTF16ToString(buffer), nil
}
