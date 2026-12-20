package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

type syncService struct {
	core     *engine
	dataDir  string
	syncPort int
	pair     *pairing
}

type device struct {
	ID        string   `json:"deviceID"`
	Name      string   `json:"name"`
	Addresses []string `json:"addresses"`
}

type folderDevice struct {
	ID string `json:"deviceID"`
}

type folder struct {
	ID      string         `json:"id"`
	Label   string         `json:"label"`
	Path    string         `json:"path"`
	Paused  bool           `json:"paused"`
	Devices []folderDevice `json:"devices"`
}

type engineStatus struct {
	ID              string `json:"myID"`
	ListenAddresses map[string]struct {
		Error string `json:"error"`
	} `json:"connectionServiceStatus"`
}

type link struct {
	Connected bool   `json:"connected"`
	Address   string `json:"address"`
	Type      string `json:"type"`
}

type shareOffer struct {
	Label            string `json:"label"`
	ReceiveEncrypted bool   `json:"receiveEncrypted"`
	RemoteEncrypted  bool   `json:"remoteEncrypted"`
}

type pendingFolders map[string]struct {
	OfferedBy map[string]shareOffer `json:"offeredBy"`
}

type deviceView struct {
	device
	link
}

type folderView struct {
	folder
	State         string  `json:"state"`
	RemoteState   string  `json:"remoteState"`
	Progress      float64 `json:"progress"`
	RemotePercent float64 `json:"remotePercent"`
	Files         int64   `json:"files"`
	Bytes         int64   `json:"bytes"`
	Error         string  `json:"error,omitempty"`
}

type invitation struct {
	ID     string `json:"id"`
	Device string `json:"device"`
	Label  string `json:"label"`
}

type syncView struct {
	ID          string       `json:"id"`
	Hostname    string       `json:"hostname"`
	Addresses   []string     `json:"addresses"`
	Devices     []deviceView `json:"devices"`
	Folders     []folderView `json:"folders"`
	Invites     []invitation `json:"invites"`
	Port        int          `json:"port"`
	Pairing     pairStatus   `json:"pairing"`
	ListenError string       `json:"listenError,omitempty"`
}

type form struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Address  string `json:"address"`
	Label    string `json:"label"`
	Path     string `json:"path"`
	Device   string `json:"device"`
	Paused   bool   `json:"paused"`
	Password string `json:"password,omitempty"`
}

var (
	deviceID      = regexp.MustCompile(`^[A-Z2-7]{7}(-[A-Z2-7]{7}){7}$`)
	folderID      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	localNetworks = []string{
		"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "127.0.0.0/8",
		"fc00::/7", "fe80::/10", "::1/128",
	}
)

func (d *syncService) get(ctx context.Context, path string, output any) error {
	return d.core.request(ctx, http.MethodGet, "/rest"+path, nil, output)
}

func (d *syncService) state(ctx context.Context) (*syncView, error) {
	state := &syncView{
		Addresses: lanAddresses(), Devices: []deviceView{}, Folders: []folderView{},
		Invites: []invitation{}, Port: d.syncPort,
	}
	state.Hostname, _ = os.Hostname()
	var status engineStatus
	var devices []device
	var folders []folder
	var connections struct {
		Peers map[string]link `json:"connections"`
	}
	var offers pendingFolders
	for _, query := range []struct {
		path   string
		output any
	}{
		{"/system/status", &status}, {"/config/devices", &devices}, {"/config/folders", &folders},
		{"/system/connections", &connections}, {"/cluster/pending/folders", &offers},
	} {
		if err := d.get(ctx, query.path, query.output); err != nil {
			return nil, err
		}
	}
	state.ID = status.ID
	state.Pairing = d.pair.status()
	for _, listener := range status.ListenAddresses {
		if listener.Error != "" {
			state.ListenError = listener.Error
		}
	}
	for _, peer := range devices {
		if peer.ID != status.ID {
			state.Devices = append(state.Devices, deviceView{peer, connections.Peers[peer.ID]})
		}
	}
	for _, f := range folders {
		state.Folders = append(state.Folders, d.folderStatus(ctx, f, status.ID, connections.Peers))
	}
	for id, invite := range offers {
		for deviceID, offer := range invite.OfferedBy {
			if !offer.RemoteEncrypted && !offer.ReceiveEncrypted {
				state.Invites = append(state.Invites, invitation{id, deviceID, offer.Label})
			}
		}
	}
	sort.Slice(state.Invites, func(i, j int) bool { return state.Invites[i].ID < state.Invites[j].ID })
	return state, nil
}

func (d *syncService) folderStatus(ctx context.Context, f folder, self string, peers map[string]link) folderView {
	view := folderView{folder: f, State: "checking", RemotePercent: -1}
	if f.Paused {
		view.State = "paused"
		return view
	}
	var status struct {
		State     string `json:"state"`
		Errors    int64  `json:"pullErrors"`
		Error     string `json:"error"`
		Files     int64  `json:"localFiles"`
		Bytes     int64  `json:"localBytes"`
		Need      int64  `json:"needTotalItems"`
		NeedBytes int64  `json:"needBytes"`
		Global    int64  `json:"globalBytes"`
	}
	query := "?folder=" + url.QueryEscape(f.ID)
	if err := d.get(ctx, "/db/status"+query, &status); err != nil {
		view.State, view.Error = "error", err.Error()
		return view
	}
	view.State, view.Files, view.Bytes = status.State, status.Files, status.Bytes
	view.Progress = 100
	if status.Need > 0 {
		view.Progress = 0
		if status.Global > 0 {
			view.Progress = max(0, min(99, 100*(1-float64(status.NeedBytes)/float64(status.Global))))
		}
	}
	if status.Error != "" || status.Errors > 0 {
		view.State, view.Error = "error", status.Error
		if view.Error == "" {
			view.Error = fmt.Sprintf("%d 个项目暂时无法同步", status.Errors)
		}
	}
	view.RemoteState = "unshared"
	for _, peer := range f.Devices {
		if peer.ID == self {
			continue
		}
		if !peers[peer.ID].Connected {
			view.RemoteState = "offline"
			continue
		}
		var remote struct {
			Percent float64 `json:"completion"`
			State   string  `json:"remoteState"`
			Needed  int64   `json:"needItems"`
			Deletes int64   `json:"needDeletes"`
		}
		if err := d.get(ctx, "/db/completion"+query+"&device="+url.QueryEscape(peer.ID), &remote); err != nil {
			view.RemoteState = "unknown"
			continue
		}
		view.RemoteState, view.RemotePercent = remote.State, remote.Percent
		if remote.Needed > 0 || remote.Deletes > 0 {
			view.RemotePercent = min(view.RemotePercent, 99)
		}
		break
	}
	return view
}

func (d *syncService) perform(ctx context.Context, route string, input form) error {
	switch route {
	case "pair/start":
		return d.startPair(ctx, input.Password)
	case "pair/cancel":
		d.pair.cancel()
		return nil
	case "device/save":
		return d.saveDevice(ctx, input)
	case "device/remove":
		if !deviceID.MatchString(input.ID) {
			return errors.New("设备码无效")
		}
		var status engineStatus
		if err := d.get(ctx, "/system/status", &status); err != nil {
			return err
		}
		if input.ID == status.ID {
			return errors.New("不能移除本机")
		}
		return d.core.request(ctx, http.MethodDelete, "/rest/config/devices/"+input.ID, nil, nil)
	case "folder/add", "folder/accept":
		return d.saveFolder(ctx, input, route == "folder/accept")
	case "scan":
		return d.core.request(ctx, http.MethodPost, "/rest/db/scan", nil, nil)
	case "folder/pause", "folder/remove", "folder/open", "folder/versions":
		return d.folderAction(ctx, route, input)
	default:
		return errors.New("无效操作")
	}
}

func (d *syncService) saveDevice(ctx context.Context, input form) error {
	id := strings.ToUpper(strings.Join(strings.Fields(input.ID), ""))
	if !deviceID.MatchString(id) {
		return errors.New("请粘贴另一台电脑显示的完整设备码")
	}
	var status engineStatus
	if err := d.get(ctx, "/system/status", &status); err != nil {
		return err
	}
	if status.ID == id {
		return errors.New("这是本机的设备码。请使用另一台电脑的设备码")
	}
	name := strings.TrimSpace(input.Name)
	if utf8.RuneCountInString(name) > 60 {
		return errors.New("设备名称最多 60 个字符")
	}
	if name == "" {
		name = "对端电脑"
	}
	addresses := []string{"dynamic"}
	if text := strings.TrimSpace(input.Address); text != "" {
		endpoint, err := manualAddress(text, d.syncPort)
		if err != nil {
			return err
		}
		addresses = append([]string{endpoint}, addresses...)
	}
	endpoint := "/rest/config/devices/" + id
	var devices []device
	if err := d.get(ctx, "/config/devices", &devices); err != nil {
		return err
	}
	for _, peer := range devices {
		if peer.ID == id {
			return d.core.request(ctx, http.MethodPatch, endpoint, map[string]any{
				"name": name, "addresses": addresses, "allowedNetworks": localNetworks,
			}, nil)
		}
	}
	payload := map[string]any{
		"deviceID": id, "name": name, "addresses": addresses, "allowedNetworks": localNetworks,
		"autoAcceptFolders": false, "introducer": false,
	}
	return d.core.request(ctx, http.MethodPost, "/rest/config/devices", payload, nil)
}

func (d *syncService) saveFolder(ctx context.Context, input form, accepting bool) error {
	if !deviceID.MatchString(input.Device) {
		return errors.New("请先添加另一台电脑")
	}
	var status engineStatus
	var devices []device
	var folders []folder
	if err := d.get(ctx, "/system/status", &status); err != nil {
		return err
	}
	if err := d.get(ctx, "/config/devices", &devices); err != nil {
		return err
	}
	found := false
	for _, peer := range devices {
		found = found || (peer.ID == input.Device && peer.ID != status.ID)
	}
	if !found {
		return errors.New("该设备尚未添加")
	}

	label := strings.TrimSpace(input.Label)
	id := input.ID
	if accepting {
		var offers pendingFolders
		if err := d.get(ctx, "/cluster/pending/folders", &offers); err != nil {
			return err
		}
		offer, available := offers[id].OfferedBy[input.Device]
		if !available || offer.ReceiveEncrypted || offer.RemoteEncrypted || !folderID.MatchString(id) {
			return errors.New("这条文件夹邀请已失效，请刷新后重试")
		}
		label = offer.Label
	} else {
		if label == "" || utf8.RuneCountInString(label) > 80 {
			return errors.New("请输入 1 至 80 个字符的文件夹名称")
		}
		id = "ls-" + strings.ToLower(rand.Text())
	}
	if label == "" {
		label = "共享文件夹"
	}
	if err := d.get(ctx, "/config/folders", &folders); err != nil {
		return err
	}
	path, err := checkFolderPath(input.Path, d.dataDir)
	if err != nil {
		return err
	}
	for _, other := range folders {
		if id == other.ID {
			return errors.New("该文件夹已添加")
		}
		if pathContains(other.Path, path) || pathContains(path, other.Path) {
			return errors.New("这个目录与已同步的文件夹重叠，请选择另一个目录")
		}
	}
	payload := map[string]any{
		"id": id, "label": label, "path": path, "type": "sendreceive",
		"devices":          []folderDevice{{status.ID}, {input.Device}},
		"fsWatcherEnabled": true, "fsWatcherDelayS": 2, "rescanIntervalS": 60,
		"ignorePerms": true,
		"versioning": map[string]any{
			"type": "simple", "params": map[string]string{"keep": "5", "cleanoutDays": "30"},
		},
	}
	return d.core.request(ctx, http.MethodPost, "/rest/config/folders", payload, nil)
}

func (d *syncService) folderAction(ctx context.Context, action string, input form) error {
	if !folderID.MatchString(input.ID) {
		return errors.New("文件夹 ID 无效")
	}
	endpoint := "/config/folders/" + input.ID
	switch action {
	case "folder/pause":
		return d.core.request(ctx, http.MethodPatch, "/rest"+endpoint, map[string]bool{"paused": input.Paused}, nil)
	case "folder/remove":
		return d.core.request(ctx, http.MethodDelete, "/rest"+endpoint, nil, nil)
	}
	var existing folder
	if err := d.get(ctx, endpoint, &existing); err != nil {
		return err
	}
	path := existing.Path
	if action == "folder/versions" {
		path = filepath.Join(path, ".stversions")
		if _, err := os.Stat(path); err != nil {
			return errors.New("这台电脑还没有收到可归档的覆盖或删除操作")
		}
	}
	return openFolder(path)
}

func checkFolderPath(input, dataDir string) (string, error) {
	path := strings.TrimSpace(input)
	if !filepath.IsAbs(path) || (runtime.GOOS == "windows" && strings.HasPrefix(path, `\\`)) {
		return "", errors.New("请选择本机磁盘上文件夹的完整路径")
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", errors.New("找不到该文件夹，请先创建或重新选择")
	}
	info, err := os.Stat(realPath)
	if err != nil || !info.IsDir() {
		return "", errors.New("请选择一个可访问的文件夹")
	}
	if filepath.Dir(realPath) == realPath {
		return "", errors.New("请选择磁盘内的一个文件夹")
	}
	if resolved, err := filepath.EvalSymlinks(dataDir); err == nil {
		dataDir = resolved
	}
	if pathContains(realPath, dataDir) || pathContains(dataDir, realPath) {
		return "", errors.New("请把同步文件夹放在应用数据目录之外")
	}
	return realPath, nil
}

func pathContains(parent, child string) bool {
	parent, child = filepath.Clean(parent), filepath.Clean(child)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		parent, child = strings.ToLower(parent), strings.ToLower(child)
	}
	relative, err := filepath.Rel(parent, child)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator))
}

func manualAddress(input string, port int) (string, error) {
	addr, err := netip.ParseAddr(input)
	if err != nil {
		pair, pairErr := netip.ParseAddrPort(input)
		if pairErr != nil || pair.Port() == 0 {
			return "", errors.New("请输入局域网 IP，例如 192.168.1.20 或 192.168.1.20:46282")
		}
		addr, port = pair.Addr(), int(pair.Port())
	}
	addr = addr.Unmap()
	if !addr.IsPrivate() && !addr.IsLinkLocalUnicast() && !addr.IsLoopback() {
		return "", errors.New("此应用只接受局域网地址")
	}
	return "tcp://" + net.JoinHostPort(addr.String(), strconv.Itoa(port)), nil
}

func lanAddresses() []string {
	result := []string{}
	addresses, _ := net.InterfaceAddrs()
	for _, entry := range addresses {
		prefix, err := netip.ParsePrefix(entry.String())
		if err == nil && prefix.Addr().Is4() && (prefix.Addr().IsPrivate() || prefix.Addr().IsLinkLocalUnicast()) {
			result = append(result, prefix.Addr().String())
		}
	}
	sort.Strings(result)
	return result
}
