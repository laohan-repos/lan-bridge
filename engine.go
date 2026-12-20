package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type engine struct {
	client  *http.Client
	base    string
	key     string
	done    chan struct{}
	process *os.Process
	logPath string
}

var errCoreProfileLocked = errors.New("同步组件正在等待上一版释放配置")

func startEngine(ctx context.Context, path, dataDir string, syncPort int) (*engine, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err != nil {
		return nil, errors.New("找不到随应用打包的同步组件。请重新解压完整应用包")
	}
	dir := filepath.Join(dataDir, "engine")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	configPath := filepath.Join(dir, "config.xml")
	if _, err := os.Stat(configPath); errors.Is(err, os.ErrNotExist) {
		generate := exec.CommandContext(ctx, path, "generate", "--home="+dir,
			"--no-port-probing", "--gui-user=local", "--gui-password=-")
		generate.Env = coreEnvironment()
		generate.Stdin = strings.NewReader(rand.Text() + "\n")
		hideConsole(generate)
		if output, err := generate.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("初始化同步组件失败: %w\n%s", err, output)
		}
	} else if err != nil {
		return nil, err
	}

	// Apply LAN settings before the engine opens any network sockets.
	key := rand.Text()
	gui, err := spareLocalAddress()
	if err != nil {
		return nil, err
	}
	if err := configureEngine(configPath, gui, key, syncPort); err != nil {
		return nil, fmt.Errorf("无法写入局域网配置: %w", err)
	}
	logPath := filepath.Join(dir, "syncthing.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(path, "serve", "--home="+dir, "--no-browser", "--no-restart",
		"--no-upgrade", "--no-port-probing")
	cmd.Env = append(coreEnvironment(), "STMONITORED=yes")
	cmd.Stderr, cmd.Stdout = logFile, logFile
	hideConsole(cmd)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, fmt.Errorf("无法启动同步组件: %w", err)
	}
	_ = logFile.Close()
	core := &engine{
		client: localHTTP(5 * time.Second), base: "http://" + gui, key: key,
		done: make(chan struct{}), process: cmd.Process, logPath: logPath,
	}
	go func() {
		_ = cmd.Wait()
		close(core.done)
	}()
	deadline, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := core.request(deadline, http.MethodGet, "/rest/system/ping", nil, nil); err == nil {
			return core, nil
		}
		select {
		case <-core.done:
			if data, err := os.ReadFile(logPath); err == nil && bytes.Contains(data, []byte("Failed to acquire lock")) {
				return nil, errCoreProfileLocked
			}
			return nil, fmt.Errorf("同步组件启动失败。运行日志位于 %s", logPath)
		case <-deadline.Done():
			core.close()
			return nil, fmt.Errorf("同步组件启动超时。运行日志位于 %s", logPath)
		case <-tick.C:
		}
	}
}

func coreEnvironment() []string {
	// Keep a separately installed Syncthing's environment from changing this app's settings.
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "STHOMEDIR", "STCONFDIR", "STDATADIR", "STGUIADDRESS", "STGUIAPIKEY",
			"STNODEFAULTFOLDER", "STMONITORED", "STGUIASSETS", "STNOUPGRADE",
			"STNORESTART", "STRESTART", "STLOCKADDR", "STLOCKTIMEOUT":
			continue
		}
		env = append(env, entry)
	}
	return append(env, "STNODEFAULTFOLDER=1")
}

func spareLocalAddress() (string, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer listener.Close()
	return listener.Addr().String(), nil
}

func configureEngine(path, gui, key string, port int) error {
	original, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	groups := map[string]map[string]string{
		"gui": {"address": gui, "apikey": key},
		"options": {
			"listenAddress": fmt.Sprintf("tcp://0.0.0.0:%d", port),
			"relaysEnabled": "false", "natEnabled": "false", "globalAnnounceEnabled": "false",
			"localAnnounceEnabled": "true", "urAccepted": "-1", "crashReportingEnabled": "false",
			"autoUpgradeIntervalH": "0", "releasesURL": "", "stunServer": "", "startBrowser": "false",
			"reconnectionIntervalS": "8",
		},
	}
	reader := xml.NewDecoder(bytes.NewReader(original))
	var result bytes.Buffer
	writer := xml.NewEncoder(&result)
	var depth int
	var active map[string]string
	for {
		token, err := reader.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		switch element := token.(type) {
		case xml.StartElement:
			if depth == 1 {
				active = groups[element.Name.Local]
			}
			if depth == 2 {
				if value, replace := active[element.Name.Local]; replace {
					if err := reader.Skip(); err != nil {
						return err
					}
					if err := writer.EncodeElement(value, element); err != nil {
						return err
					}
					delete(active, element.Name.Local)
					continue
				}
			}
			depth++
		case xml.EndElement:
			depth--
			if depth == 1 {
				for name, value := range active {
					start := xml.StartElement{Name: xml.Name{Local: name}}
					if err := writer.EncodeElement(value, start); err != nil {
						return err
					}
				}
				active = nil
				delete(groups, element.Name.Local)
			}
		}
		if err := writer.EncodeToken(token); err != nil {
			return err
		}
	}
	if len(groups) != 0 {
		return errors.New("同步组件配置缺少 GUI 或网络设置")
	}
	if err := writer.Flush(); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), "settings-*.xml")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, writeError := temp.Write(result.Bytes())
	closeError := temp.Close()
	if err := errors.Join(writeError, closeError); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}

func (e *engine) request(ctx context.Context, method, endpoint string, input, output any) error {
	var body io.Reader
	if input != nil {
		raw, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, e.base+endpoint, body)
	if err != nil {
		return err
	}
	req.Header.Set("X-API-Key", e.key)
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("本机同步组件暂时没有响应")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("同步组件返回 %d：%s", resp.StatusCode, strings.TrimSpace(string(message)))
	}
	if output == nil {
		_, err := io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return err
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(output)
}

func (e *engine) close() {
	select {
	case <-e.done:
		return
	default:
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = e.request(ctx, http.MethodPost, "/rest/system/shutdown", nil, nil)
	select {
	case <-e.done:
	case <-time.After(4 * time.Second):
		_ = e.process.Kill()
		<-e.done
	}
	e.client.CloseIdleConnections()
}
