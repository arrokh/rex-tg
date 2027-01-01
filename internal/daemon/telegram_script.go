package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Every Mini App page needs Telegram's own script before anything else. A phone
// keeps it for four days, and then gets it again from telegram.org: 128 KB
// without compression, over a new and often far connection (seen: 1.4 s), while
// the page is empty. So rex-tg gets it once a day and serves it with its own
// files. Until it has one, the pages load it from telegram.org.

const (
	telegramScriptKey  = "telegram_script" // <Unix seconds>|<script>
	telegramScriptAge  = 24 * time.Hour
	telegramScriptWait = time.Hour // after a failure
	maxTelegramScript  = 1 << 20
)

// telegramScript is the script to serve, or nil.
func (d *daemon) telegramScript() []byte {
	js, _ := d.telegramJS.Load().([]byte)
	return js
}

// keepTelegramScript loads the script that an earlier run stored, and keeps it
// new (a worker).
func (d *daemon) keepTelegramScript(ctx context.Context, address string, proxy *url.URL) {
	at := time.Time{}
	if v, ok, err := d.st.Get(ctx, telegramScriptKey); err == nil && ok {
		if sec, js, found := strings.Cut(v, "|"); found && checkTelegramScript([]byte(js)) == nil {
			n, _ := strconv.ParseInt(sec, 10, 64)
			at = time.Unix(n, 0)
			d.telegramJS.Store([]byte(js))
		}
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if proxy != nil {
		tr.Proxy = http.ProxyURL(proxy)
	}
	hc := &http.Client{Transport: tr, Timeout: 30 * time.Second}
	for {
		wait := telegramScriptAge - d.now().Sub(at)
		if wait <= 0 {
			js, err := getTelegramScript(ctx, hc, address)
			if err == nil {
				err = d.st.Set(ctx, telegramScriptKey, fmt.Sprintf("%d|%s", d.now().Unix(), js))
			}
			if ctx.Err() != nil {
				return
			}
			if js != nil {
				d.telegramJS.Store(js)
			}
			wait = telegramScriptAge
			if err != nil {
				d.log.Info("Telegram's page script not renewed", "err", err)
				wait = telegramScriptWait
			}
			at = d.now().Add(wait - telegramScriptAge)
		}
		if !sleepCtx(ctx, wait) {
			return
		}
	}
}

func getTelegramScript(ctx context.Context, hc *http.Client, address string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	js, err := io.ReadAll(io.LimitReader(resp.Body, maxTelegramScript+1))
	if err != nil {
		return nil, err
	}
	if err := checkTelegramScript(js); err != nil {
		return nil, err
	}
	return js, nil
}

// checkTelegramScript refuses a page of a provider or a proxy.
func checkTelegramScript(js []byte) error {
	switch {
	case len(js) > maxTelegramScript:
		return errors.New("the script is too large")
	case !bytes.Contains(js, []byte("window.Telegram")) || bytes.HasPrefix(bytes.TrimSpace(js), []byte("<")):
		return errors.New("the answer is not the script")
	}
	return nil
}
