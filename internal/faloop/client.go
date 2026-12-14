package faloop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ssoe/HoneyHunts/internal/engine"
	"github.com/ssoe/HoneyHunts/internal/seed"
)

const (
	DefaultBaseURL         = "https://faloop.app"
	defaultDCSyncDelay     = 150 * time.Millisecond
	defaultMinBackoff      = 2 * time.Second
	defaultMaxBackoff      = 60 * time.Second
	defaultHealthyReset    = 30 * time.Second
	maxHTTPBodyBytes       = 8 << 20 // 8 MiB safety cap
	faloopBrowserUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

// EventHandler receives live normalized S-rank events from Faloop's Socket.IO stream.
type EventHandler func(ev engine.FaloopEvent)

// WindowSyncHandler receives individual S-rank timers during 11-DC startup/reconnect backfill.
type WindowSyncHandler func(worldID uint16, mobID uint32, instanceID uint8, killedAt time.Time, prevStartedAt *time.Time, now time.Time) bool

// Options configures the Faloop Engine.IO v4 HTTP long-polling client.
type Options struct {
	Enabled     bool
	BaseURL     string
	StartupSync bool
	DCSyncDelay time.Duration // Default 150ms; negative disables delay (for unit tests)
	Transport   http.RoundTripper
}

type guestSession struct {
	sessionID string
	jwt       string
	mintedAt  time.Time
}

// Client connects anonymously to Faloop via Engine.IO v4 HTTP long-polling (never WebSocket),
// streams live S-rank death/undo events, and optionally backfills all 11 DCs on connect.
type Client struct {
	opts       Options
	lookup     *Lookup
	onEvent    EventHandler
	onWindow   WindowSyncHandler
	logger     *slog.Logger
	dcDelay    time.Duration
	baseURL    string
	originURL  string
	refererURL string

	mu             sync.RWMutex
	connected      bool
	lastError      string
	reconnects     uint64
	eventsReceived uint64
	syncRuns       uint64
	windowsSynced  uint64
}

func NewClient(opts Options, bundle *seed.Bundle, onEvent EventHandler, onWindow WindowSyncHandler, logger *slog.Logger) *Client {
	base := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if base == "" {
		base = DefaultBaseURL
	}
	if logger == nil {
		logger = slog.Default()
	}

	dcDelay := opts.DCSyncDelay
	if dcDelay == 0 {
		dcDelay = defaultDCSyncDelay
	} else if dcDelay < 0 {
		dcDelay = 0
	}

	origin := base
	if parsed, err := url.Parse(base); err == nil && parsed.Scheme != "" && parsed.Host != "" {
		origin = parsed.Scheme + "://" + parsed.Host
	}

	return &Client{
		opts:       opts,
		lookup:     NewLookup(bundle),
		onEvent:    onEvent,
		onWindow:   onWindow,
		logger:     logger,
		dcDelay:    dcDelay,
		baseURL:    base,
		originURL:  origin,
		refererURL: origin + "/",
	}
}

// Run maintains the Faloop guest session and long-polling loop until ctx is cancelled.
func (c *Client) Run(ctx context.Context) {
	if !c.opts.Enabled {
		c.logger.Info("faloop backup client disabled via config")
		return
	}

	c.logger.Info("starting faloop backup client",
		"base_url", c.baseURL,
		"startup_sync", c.opts.StartupSync,
		"s_ranks_indexed", c.lookup.MobCount(),
		"worlds_indexed", c.lookup.WorldCount(),
	)

	backoff := defaultMinBackoff
	firstAttempt := true

	for {
		if ctx.Err() != nil {
			return
		}
		if !firstAttempt {
			c.mu.Lock()
			c.reconnects++
			c.mu.Unlock()
		}
		firstAttempt = false

		startedAt := time.Now()
		err := c.runSession(ctx)
		c.setDisconnected()

		if ctx.Err() != nil {
			return
		}

		if err != nil {
			c.setError(err.Error())
			c.logger.Warn("faloop session ended; reconnecting", "err", err, "backoff", backoff.String())
		}

		if time.Since(startedAt) >= defaultHealthyReset {
			backoff = defaultMinBackoff
		}

		// Exponential backoff with +/-20% jitter.
		jitterFactor := 0.8 + rand.Float64()*0.4
		wait := time.Duration(float64(backoff) * jitterFactor)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}

		backoff *= 2
		if backoff > defaultMaxBackoff {
			backoff = defaultMaxBackoff
		}
	}
}

func (c *Client) runSession(ctx context.Context) error {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return fmt.Errorf("create cookie jar: %w", err)
	}
	httpClient := &http.Client{
		Jar:       jar,
		Transport: c.opts.Transport,
	}

	// Step 1 & 2: Two-step guest session bootstrap.
	sess, err := c.bootstrapGuestSession(ctx, httpClient)
	if err != nil {
		return err
	}

	// Step 3: Open Engine.IO v4 session over HTTP long-polling.
	openBody, err := c.doPollGet(ctx, httpClient, c.baseURL+"/messaging/socket.io/?EIO=4&transport=polling", 20*time.Second)
	if err != nil {
		return fmt.Errorf("eio open: %w", err)
	}
	packets := SplitEngineIOPackets(openBody)
	if len(packets) == 0 {
		return errors.New("eio open returned empty body")
	}
	openInfo, err := ParseEngineIOOpen(packets[0])
	if err != nil {
		return err
	}

	// Step 4: Connect to /legacy Socket.IO namespace.
	connectPayload, _ := json.Marshal(map[string]string{"sessionid": sess.sessionID})
	connectBody := "40/legacy," + string(connectPayload)
	if err := c.doPollPost(ctx, httpClient, openInfo.SID, connectBody, 15*time.Second); err != nil {
		return fmt.Errorf("sio connect /legacy: %w", err)
	}

	readTimeout := time.Duration(openInfo.PingInterval+openInfo.PingTimeout)*time.Millisecond + 15*time.Second
	if readTimeout < 60*time.Second {
		readTimeout = 60 * time.Second
	}

	sessCtx, cancelSess := context.WithCancel(ctx)
	defer cancelSess()

	var syncWg sync.WaitGroup
	defer syncWg.Wait()

	syncedThisSession := false
	pollURL := c.baseURL + "/messaging/socket.io/?EIO=4&transport=polling&sid=" + url.QueryEscape(openInfo.SID)

	// Step 5: Long-polling read loop.
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		body, err := c.doPollGet(sessCtx, httpClient, pollURL, readTimeout)
		if err != nil {
			return fmt.Errorf("eio poll get: %w", err)
		}

		now := time.Now().UTC()

		for _, pkt := range SplitEngineIOPackets(body) {
			switch {
			case pkt == "2":
				// Engine.IO PING -> immediately reply PONG ("3").
				if err := c.doPollPost(sessCtx, httpClient, openInfo.SID, "3", 15*time.Second); err != nil {
					return fmt.Errorf("eio pong: %w", err)
				}

			case pkt == "1" || strings.HasPrefix(pkt, "41/legacy") || strings.HasPrefix(pkt, "44/legacy"):
				return fmt.Errorf("faloop server closed stream: %s", truncateForErr(pkt, 80))

			case strings.HasPrefix(pkt, "40/legacy"):
				c.setConnected()
				c.logger.Info("faloop /legacy namespace connected", "eio_sid", openInfo.SID)
				if c.opts.StartupSync && !syncedThisSession && c.onWindow != nil {
					syncedThisSession = true
					syncSess := sess
					syncWg.Add(1)
					go func() {
						defer syncWg.Done()
						c.syncAllDCs(sessCtx, httpClient, syncSess)
					}()
				}

			case strings.HasPrefix(pkt, sioLegacyEventPref):
				ev, ok, err := ParseLegacyMessage(pkt, c.lookup, now)
				if err != nil {
					c.logger.Debug("failed to parse faloop packet", "err", err)
					continue
				}
				if ok {
					c.mu.Lock()
					c.eventsReceived++
					c.mu.Unlock()
					if c.onEvent != nil {
						c.onEvent(ev)
					}
				}
			}
		}
	}
}

func (c *Client) bootstrapGuestSession(ctx context.Context, httpClient *http.Client) (guestSession, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	// 1. POST /api/auth/user/refresh with {"sessionId": null}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.baseURL+"/api/auth/user/refresh", bytes.NewReader([]byte(`{"sessionId":null}`)))
	if err != nil {
		return guestSession{}, err
	}
	c.applyCommonHeaders(req)
	req.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return guestSession{}, fmt.Errorf("faloop auth refresh: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return guestSession{}, fmt.Errorf("read auth refresh: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return guestSession{}, fmt.Errorf("faloop auth refresh HTTP %d: %s", resp.StatusCode, truncateForErr(string(body), 160))
	}

	var authResp struct {
		Success bool `json:"success"`
		Data    struct {
			SessionID string `json:"sessionId"`
			Token     string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &authResp); err != nil {
		return guestSession{}, fmt.Errorf("parse auth refresh json: %w", err)
	}
	if !authResp.Success || authResp.Data.SessionID == "" || authResp.Data.Token == "" {
		return guestSession{}, fmt.Errorf("faloop auth refresh returned unsuccessful payload")
	}

	sess := guestSession{
		sessionID: authResp.Data.SessionID,
		jwt:       authResp.Data.Token,
		mintedAt:  time.Now().UTC(),
	}

	// 2. GET /api/app?sessionId=<uuid> with raw JWT in Authorization header (NOT Bearer).
	appURL := c.baseURL + "/api/app?sessionId=" + url.QueryEscape(sess.sessionID)
	appReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, appURL, nil)
	if err != nil {
		return guestSession{}, err
	}
	c.applyCommonHeaders(appReq)
	appReq.Header.Set("Authorization", sess.jwt)

	appResp, err := httpClient.Do(appReq)
	if err != nil {
		return guestSession{}, fmt.Errorf("faloop api/app bootstrap: %w", err)
	}
	defer appResp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(appResp.Body, maxHTTPBodyBytes))

	if appResp.StatusCode != http.StatusOK {
		return guestSession{}, fmt.Errorf("faloop api/app returned HTTP %d", appResp.StatusCode)
	}

	return sess, nil
}

func (c *Client) syncAllDCs(ctx context.Context, httpClient *http.Client, sess guestSession) {
	appliedTotal := 0
	seenTotal := 0

	for idx, dcSlug := range DataCenterSlugs {
		if ctx.Err() != nil {
			return
		}
		if idx > 0 && c.dcDelay > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(c.dcDelay):
			}
		}

		// Refresh JWT if older than 10 minutes (JWT TTL is 15m).
		if time.Since(sess.mintedAt) > 10*time.Minute {
			if fresh, err := c.bootstrapGuestSession(ctx, httpClient); err == nil {
				sess = fresh
			}
		}

		entries, err := c.fetchDCWindows(ctx, httpClient, sess.jwt, dcSlug)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			c.logger.Warn("faloop dc sync failed", "dc", dcSlug, "err", err)
			continue
		}

		now := time.Now().UTC()
		seenTotal += len(entries)
		for _, entry := range entries {
			if c.onWindow(entry.WorldID, entry.MobID, entry.InstanceID, entry.StartedAt, entry.PrevStartedAt, now) {
				appliedTotal++
			}
		}
	}

	c.mu.Lock()
	c.syncRuns++
	c.windowsSynced += uint64(appliedTotal)
	c.mu.Unlock()

	c.logger.Info("faloop 11-dc catch-up sync complete",
		"dcs", len(DataCenterSlugs),
		"windows_seen", seenTotal,
		"timers_backfilled", appliedTotal,
	)
}

func (c *Client) fetchDCWindows(ctx context.Context, httpClient *http.Client, jwt, dcSlug string) ([]DCWindowEntry, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	endpoint := c.baseURL + "/api/app/data-center/" + url.PathEscape(dcSlug) + "?region=true"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	c.applyCommonHeaders(req)
	req.Header.Set("Authorization", jwt)

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncateForErr(string(body), 160))
	}

	return ParseDCWindows(body, c.lookup)
}

func (c *Client) doPollGet(ctx context.Context, httpClient *http.Client, endpoint string, timeout time.Duration) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	c.applyCommonHeaders(req)

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncateForErr(string(body), 160))
	}
	return string(body), nil
}

func (c *Client) doPollPost(ctx context.Context, httpClient *http.Client, sid, payload string, timeout time.Duration) error {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	endpoint := c.baseURL + "/messaging/socket.io/?EIO=4&transport=polling&sid=" + url.QueryEscape(sid)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, strings.NewReader(payload))
	if err != nil {
		return err
	}
	c.applyCommonHeaders(req)
	req.Header.Set("Content-Type", "text/plain;charset=UTF-8")

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncateForErr(string(body), 160))
	}
	return nil
}

func (c *Client) applyCommonHeaders(req *http.Request) {
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Origin", c.originURL)
	req.Header.Set("Referer", c.refererURL)
	req.Header.Set("User-Agent", faloopBrowserUserAgent)
}

func (c *Client) setConnected() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.connected = true
	c.lastError = ""
}

func (c *Client) setDisconnected() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.connected = false
}

func (c *Client) setError(msg string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastError = msg
}
