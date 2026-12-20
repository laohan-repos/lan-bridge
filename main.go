package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

type settings struct {
	dataDir, enginePath string
	syncPort            int
}

func readSettings() (settings, error) {
	var config settings
	flag.StringVar(&config.dataDir, "data", "", "application data directory")
	flag.StringVar(&config.enginePath, "engine", "", "bundled sync engine")
	flag.IntVar(&config.syncPort, "sync-port", 46282, "LAN sync port")
	flag.Parse()
	if config.syncPort < 1 || config.syncPort > 65535 {
		return config, errors.New("同步端口无效")
	}
	var err error
	if config.dataDir == "" {
		if local := os.Getenv("LOCALAPPDATA"); runtime.GOOS == "windows" && local != "" {
			config.dataDir = filepath.Join(local, "LanSync")
		} else {
			base, err := os.UserConfigDir()
			if err != nil {
				return config, err
			}
			config.dataDir = filepath.Join(base, "LanSync")
		}
		if legacyRunning() {
			return config, errors.New("上一版局域同步正在运行，请退出上一版后重新打开桌面版。")
		}
	}
	config.dataDir, err = filepath.Abs(config.dataDir)
	if err != nil {
		return config, err
	}
	if config.enginePath == "" {
		config.enginePath, err = bundledEngine()
	}
	return config, err
}

func newService(ctx context.Context, config settings) (*syncService, func(), error) {
	if err := os.MkdirAll(config.dataDir, 0700); err != nil {
		return nil, nil, err
	}
	unlock, err := lockProfile(filepath.Join(config.dataDir, "desktop.lock"))
	if err != nil {
		return nil, nil, fmt.Errorf("此同步配置正在使用或无法写入: %w", err)
	}
	core, err := startWithProfileRetry(ctx, config)
	if err != nil {
		unlock()
		return nil, nil, err
	}
	service := &syncService{core: core, dataDir: config.dataDir, syncPort: config.syncPort}
	service.pair = &pairing{ctx: ctx, remember: service.rememberPaired}
	return service, func() {
		service.pair.close()
		core.close()
		unlock()
	}, nil
}

func startWithProfileRetry(ctx context.Context, config settings) (*engine, error) {
	deadline := time.Now().Add(7 * time.Second)
	for {
		core, err := startEngine(ctx, config.enginePath, config.dataDir, config.syncPort)
		if !errors.Is(err, errCoreProfileLocked) || time.Now().After(deadline) {
			return core, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func legacyRunning() bool {
	client := localHTTP(450 * time.Millisecond)
	defer client.CloseIdleConnections()
	resp, err := client.Get("http://127.0.0.1:46281/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusNoContent && resp.Header.Get("X-LanSync") == "1"
}

func localHTTP(timeout time.Duration) *http.Client {
	return &http.Client{
		Transport:     &http.Transport{MaxIdleConns: 10, IdleConnTimeout: 30 * time.Second},
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
