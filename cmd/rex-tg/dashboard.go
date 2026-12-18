package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type localDashboardLaunch struct {
	Ticket string `json:"ticket"`
}

func dashboardCmd(ctx context.Context, args []string, env Env) int {
	env = env.withDefaults()
	fs := newFlags("dashboard", env)
	configPath := fs.String("config", "", "config file")
	if code, stop := parseFlags(fs, args); stop {
		return code
	}
	cfg, err := env.loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(env.Stderr, "rex-tg dashboard: %v\n", err)
		return 1
	}
	if strings.TrimSpace(cfg.MiniApp.URL) != "" && cfg.MiniAppProblem() != "" {
		fmt.Fprintf(env.Stderr, "rex-tg dashboard: %s\n", cfg.MiniAppProblem())
		return 1
	}
	base, err := localBoardBase(cfg.MiniApp.Listen)
	if err != nil {
		fmt.Fprintf(env.Stderr, "rex-tg dashboard: %v\n", err)
		return 1
	}
	endpoint := base + "/api/local/dashboard/open"
	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			Proxy: nil, // This capability is loopback-only; never send it through a proxy.
		},
	}
	launch, err := requestLocalDashboard(ctx, client, endpoint)
	if err != nil {
		var httpErr *localBoardHTTPError
		if errors.As(err, &httpErr) {
			fmt.Fprintf(env.Stderr, "rex-tg dashboard: %v\n", err)
			return 1
		}
		startPath := *configPath
		if startPath == "" {
			startPath = env.defaultConfigPath()
		}
		startErr := env.StartDaemon(ctx, startPath)
		launch, err = waitForLocalDashboard(ctx, client, endpoint)
		if err != nil {
			if startErr != nil {
				fmt.Fprintf(env.Stderr, "rex-tg dashboard: could not start the daemon: %v; %v\n", startErr, err)
			} else {
				fmt.Fprintf(env.Stderr, "rex-tg dashboard: %v\n", err)
			}
			return 1
		}
	}
	browserURL, err := localDashboardURL(base, launch.Ticket)
	if err != nil {
		fmt.Fprintf(env.Stderr, "rex-tg dashboard: %v\n", err)
		return 1
	}
	if err := env.OpenBrowser(ctx, browserURL); err != nil {
		fmt.Fprintf(env.Stderr, "rex-tg dashboard: could not open the default browser: %v\n", err)
		return 1
	}
	fmt.Fprintln(env.Stdout, "Opened the rex-tg dashboard in your browser.")
	return 0
}

func requestLocalDashboard(ctx context.Context, client *http.Client, endpoint string) (localDashboardLaunch, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return localDashboardLaunch{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return localDashboardLaunch{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var body struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&body)
		return localDashboardLaunch{}, &localBoardHTTPError{status: resp.StatusCode, message: body.Error}
	}
	var launch localDashboardLaunch
	dec := json.NewDecoder(io.LimitReader(resp.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&launch); err != nil || !localToken(launch.Ticket) {
		return localDashboardLaunch{}, errors.New("local dashboard returned an invalid launch link")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return localDashboardLaunch{}, errors.New("local dashboard returned an invalid launch link")
	}
	return launch, nil
}

func waitForLocalDashboard(ctx context.Context, client *http.Client, endpoint string) (localDashboardLaunch, error) {
	waitCtx, cancel := context.WithTimeout(ctx, localBoardStartTimeout)
	defer cancel()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	var lastErr error
	for {
		launch, err := requestLocalDashboard(waitCtx, client, endpoint)
		if err == nil {
			return launch, nil
		}
		var httpErr *localBoardHTTPError
		if errors.As(err, &httpErr) {
			return localDashboardLaunch{}, err
		}
		lastErr = err
		select {
		case <-waitCtx.Done():
			if errors.Is(waitCtx.Err(), context.Canceled) {
				return localDashboardLaunch{}, waitCtx.Err()
			}
			return localDashboardLaunch{}, fmt.Errorf("daemon did not start the local dashboard within %s (last error: %v)", localBoardStartTimeout, lastErr)
		case <-ticker.C:
		}
	}
}

func localDashboardURL(base, ticket string) (string, error) {
	if !localToken(ticket) {
		return "", errors.New("local dashboard returned an invalid launch ticket")
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	u.Path = "/dashboard"
	query := url.Values{}
	query.Set("local", "1")
	u.RawQuery = query.Encode()
	u.Fragment = "rex-tg-local=" + ticket
	return u.String(), nil
}
