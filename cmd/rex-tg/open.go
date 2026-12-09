package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"rex-tg/internal/install"
)

const localBoardStartTimeout = 15 * time.Second

type localBoardLaunch struct {
	Page   string `json:"page"`
	Ticket string `json:"ticket"`
}

type localBoardHTTPError struct {
	status  int
	message string
}

func (e *localBoardHTTPError) Error() string {
	if e.message != "" {
		return e.message
	}
	return fmt.Sprintf("local Board server returned HTTP %d", e.status)
}

func openCmd(ctx context.Context, args []string, env Env) int {
	env = env.withDefaults()
	fs := newFlags("open", env)
	configPath := fs.String("config", "", "config file")
	if code, stop := parseFlags(fs, args); stop {
		return code
	}
	cfg, err := env.loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(env.Stderr, "rex-tg open: %v\n", err)
		return 1
	}
	if strings.TrimSpace(cfg.MiniApp.URL) != "" && cfg.MiniAppProblem() != "" {
		fmt.Fprintf(env.Stderr, "rex-tg open: %s\n", cfg.MiniAppProblem())
		return 1
	}
	base, err := localBoardBase(cfg.MiniApp.Listen)
	if err != nil {
		fmt.Fprintf(env.Stderr, "rex-tg open: %v\n", err)
		return 1
	}
	endpoint := base + "/api/local/open"
	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			Proxy: nil, // This capability is loopback-only; never send it through a proxy.
		},
	}
	launch, err := requestLocalBoard(ctx, client, endpoint)
	if err != nil {
		var httpErr *localBoardHTTPError
		if errors.As(err, &httpErr) {
			fmt.Fprintf(env.Stderr, "rex-tg open: %v\n", err)
			return 1
		}
		startPath := *configPath
		if startPath == "" {
			startPath = env.defaultConfigPath()
		}
		startErr := env.StartDaemon(ctx, startPath)
		launch, err = waitForLocalBoard(ctx, client, endpoint)
		if err != nil {
			if startErr != nil {
				fmt.Fprintf(env.Stderr, "rex-tg open: could not start the daemon: %v; %v\n", startErr, err)
			} else {
				fmt.Fprintf(env.Stderr, "rex-tg open: %v\n", err)
			}
			return 1
		}
	}
	browserURL, err := localBoardURL(base, launch)
	if err != nil {
		fmt.Fprintf(env.Stderr, "rex-tg open: %v\n", err)
		return 1
	}
	if err := env.OpenBrowser(ctx, browserURL); err != nil {
		fmt.Fprintf(env.Stderr, "rex-tg open: could not open the default browser: %v\n", err)
		return 1
	}
	fmt.Fprintln(env.Stdout, "Opened the rex-tg Board in your browser.")
	return 0
}

func localBoardBase(listen string) (string, error) {
	host, portText, err := net.SplitHostPort(strings.TrimSpace(listen))
	if err != nil {
		return "", fmt.Errorf("miniapp.listen must be a loopback host and a fixed port to open the local Board")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("miniapp.listen must use a fixed port from 1 to 65535 to open the local Board")
	}
	ip := net.ParseIP(host)
	if !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
		return "", fmt.Errorf("miniapp.listen must use localhost, 127.0.0.1, or [::1] for the local Board")
	}
	return "http://" + net.JoinHostPort(host, portText), nil
}

func requestLocalBoard(ctx context.Context, client *http.Client, endpoint string) (localBoardLaunch, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return localBoardLaunch{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return localBoardLaunch{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var body struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&body)
		return localBoardLaunch{}, &localBoardHTTPError{status: resp.StatusCode, message: body.Error}
	}
	var launch localBoardLaunch
	dec := json.NewDecoder(io.LimitReader(resp.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&launch); err != nil || !localPageID(launch.Page) || !localToken(launch.Ticket) {
		return localBoardLaunch{}, errors.New("local Board returned an invalid launch link")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return localBoardLaunch{}, errors.New("local Board returned an invalid launch link")
	}
	return launch, nil
}

func waitForLocalBoard(ctx context.Context, client *http.Client, endpoint string) (localBoardLaunch, error) {
	waitCtx, cancel := context.WithTimeout(ctx, localBoardStartTimeout)
	defer cancel()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	var lastErr error
	for {
		launch, err := requestLocalBoard(waitCtx, client, endpoint)
		if err == nil {
			return launch, nil
		}
		var httpErr *localBoardHTTPError
		if errors.As(err, &httpErr) {
			return localBoardLaunch{}, err
		}
		lastErr = err
		select {
		case <-waitCtx.Done():
			if errors.Is(waitCtx.Err(), context.Canceled) {
				return localBoardLaunch{}, waitCtx.Err()
			}
			return localBoardLaunch{}, fmt.Errorf("daemon did not start the local Board within %s (last error: %v)", localBoardStartTimeout, lastErr)
		case <-ticker.C:
		}
	}
}

func localPageID(value string) bool {
	if len(value) != 24 {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func localToken(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func localBoardURL(base string, launch localBoardLaunch) (string, error) {
	if !localPageID(launch.Page) || !localToken(launch.Ticket) {
		return "", errors.New("local Board returned an invalid launch link")
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	u.Path = "/app"
	query := url.Values{}
	query.Set("p", launch.Page)
	query.Set("tab", "board")
	query.Set("local", "1")
	u.RawQuery = query.Encode()
	u.Fragment = "rex-tg-local=" + launch.Ticket
	return u.String(), nil
}

func startLocalDaemon(ctx context.Context, env Env, configPath string) error {
	label := install.DefaultPaths(env.Home, "").Label
	target := fmt.Sprintf("gui/%s/%s", env.UID, label)
	if _, err := env.Runner(ctx, "launchctl", "print", target); err == nil {
		if _, err := env.Runner(ctx, "launchctl", "kickstart", target); err == nil {
			return nil
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	executable, err := env.Executable()
	if err != nil {
		return fmt.Errorf("find the rex-tg binary: %w", err)
	}
	cmd := exec.Command(executable, "daemon", "--config", configPath)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start rex-tg daemon: %w", err)
	}
	return cmd.Process.Release()
}
