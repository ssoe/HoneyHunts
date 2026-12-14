package sonar

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"time"

	"github.com/gorilla/websocket"
)

type Handler func(Packet)

type Client struct {
	url     string
	handler Handler
	logger  *slog.Logger
}

func NewClient(url string, handler Handler, logger *slog.Logger) *Client {
	return &Client{
		url:     url,
		handler: handler,
		logger:  logger,
	}
}

func (c *Client) Run(ctx context.Context) error {
	if c.url == "" {
		c.logger.Warn("SONAR_WSS_URL is empty; live Sonar ingestion disabled")
		<-ctx.Done()
		return ctx.Err()
	}

	backoff := time.Second
	const maxBackoff = 30 * time.Second

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		connectedAt := time.Now()
		err := c.connectAndRead(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}

		if time.Since(connectedAt) > 60*time.Second {
			backoff = time.Second
		}

		jitter := time.Duration(rand.Int64N(int64(500 * time.Millisecond)))
		wait := backoff + jitter
		c.logger.Warn("sonar websocket disconnected; reconnecting", "err", err, "retry_in", wait.Round(time.Millisecond))

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}

		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (c *Client) connectAndRead(ctx context.Context) error {
	dialer := websocket.Dialer{
		Proxy:            http.ProxyFromEnvironment,
		HandshakeTimeout: 15 * time.Second,
	}

	conn, _, err := dialer.DialContext(ctx, c.url, nil)
	if err != nil {
		return err
	}
	defer conn.Close()

	c.logger.Info("connected to Sonar WebSocket", "url", c.url)

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
			_ = conn.Close()
		case <-done:
		}
	}()

	const readTimeout = 90 * time.Second
	conn.SetReadLimit(1 << 20)
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(readTimeout))
	})

	for {
		_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
		msgType, raw, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		if msgType != websocket.TextMessage && msgType != websocket.BinaryMessage {
			continue
		}

		pkt, err := ParsePacket(raw, time.Now().UTC())
		if err != nil {
			if !errors.Is(err, ErrIgnoredEvent) {
				c.logger.Debug("malformed sonar packet", "err", err)
			}
			continue
		}
		if c.handler != nil {
			c.handler(pkt)
		}
	}
}
