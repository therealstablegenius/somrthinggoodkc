package main

// Tiny key-value writer: Upstash Redis REST (readable from the edge) and/or a local Redis (RESP).

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type KV struct {
	upURL, upTok string
	redis        string
}

func newKV(c *Config) *KV { return &KV{upURL: strings.TrimRight(c.Upstash.URL, "/"), upTok: c.Upstash.Token, redis: c.Redis} }

func (k *KV) Set(key, val string, ttl time.Duration) error {
	var firstErr error
	if k.upURL != "" {
		body, _ := json.Marshal([]any{"SET", key, val, "EX", int(ttl.Seconds())})
		req, _ := http.NewRequest("POST", k.upURL, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+k.upTok)
		if resp, err := http.DefaultClient.Do(req); err != nil {
			firstErr = err
		} else {
			resp.Body.Close()
			if resp.StatusCode >= 300 {
				firstErr = fmt.Errorf("upstash: %s", resp.Status)
			}
		}
	}
	if k.redis != "" {
		if err := k.resp("SET", key, val, "EX", strconv.Itoa(int(ttl.Seconds()))); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (k *KV) resp(args ...string) error {
	u, err := url.Parse(k.redis)
	if err != nil {
		return err
	}
	c, err := net.DialTimeout("tcp", u.Host, 3*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	var b bytes.Buffer
	if pw, ok := u.User.Password(); ok {
		fmt.Fprintf(&b, "*2\r\n$4\r\nAUTH\r\n$%d\r\n%s\r\n", len(pw), pw)
	}
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	c.Write(b.Bytes())
	r := bufio.NewReader(c)
	for i := 0; i < 1+boolInt(u.User != nil); i++ {
		line, err := r.ReadString('\n')
		if err != nil {
			return err
		}
		if strings.HasPrefix(line, "-") {
			return fmt.Errorf("redis: %s", strings.TrimSpace(line))
		}
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
