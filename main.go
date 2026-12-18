package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	log.SetFlags(0)
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func (p Plugin) connect(ctx context.Context) ([]Operation, func(), error) {
	if p.Disabled {
		return nil, func() {}, nil
	}
	var available []Operation
	for i, d := range p.Tools {
		if len(d.Argv) > 0 {
			if _, e := exec.LookPath(d.Argv[0]); e != nil {
				log.Printf("%s_%s offline: command unavailable", p.Name, d.Name)
				continue
			}
		}
		if d.AuthEnv != "" && os.Getenv(d.AuthEnv) == "" {
			log.Printf("%s_%s offline: credential unavailable", p.Name, d.Name)
			continue
		}
		available = append(available, p.local[i])
	}
	if p.MCP == nil {
		return available, func() {}, nil
	}
	ops, closeRemote, err := remoteOps(ctx, p.Name, *p.MCP)
	if err != nil {
		return available, func() {}, err
	}
	return append(ops, available...), closeRemote, nil
}

func (p Plugin) check() (string, bool) {
	if p.Disabled {
		return "disabled", true
	}
	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()
	ops, cleanup, err := p.connect(ctx)
	defer cleanup()
	if err != nil {
		return err.Error(), false
	}
	h := p.Health
	if h == nil {
		if p.MCP != nil {
			return "discovered", true
		}
		return "no probe", false
	}
	args := json.RawMessage("{}")
	if h.Args != nil {
		args, err = json.Marshal(h.Args)
		if err != nil {
			return "invalid probe", false
		}
	}
	for _, op := range ops {
		if op.Spec.Name != p.Name+"_"+h.Tool {
			continue
		}
		r, e := op.Invoke(ctx, args)
		if e != nil || r == nil || r.IsError {
			return "probe failed", false
		}
		if h.Match == "" {
			return "ok", true
		}
		re := regexp.MustCompile(h.Match)
		for _, part := range r.Content {
			if text, ok := part.(*mcp.TextContent); ok && re.MatchString(text.Text) {
				return "ok", true
			}
		}
		return "unexpected result (check login)", false
	}
	return "probe missing", false
}

type live struct {
	sync.RWMutex
	handler http.Handler
	cleanup func()
}

func (l *live) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.RLock()
	defer l.RUnlock()
	l.handler.ServeHTTP(w, r)
}

func (l *live) install(ctx context.Context, c *Config) error {
	if _, err := newHandler(c.Accounts, nil); err != nil {
		return err
	}
	var ops []Operation
	var closes []func()
	cleanup := func() {
		for _, fn := range closes {
			fn()
		}
	}
	for _, p := range c.loaded {
		local, closePlugin, err := p.connect(ctx)
		if err != nil {
			log.Printf("%s MCP offline: %v", p.Name, err)
		}
		ops = append(ops, local...)
		closes = append(closes, closePlugin)
	}
	handler, err := newHandler(c.Accounts, ops)
	if err != nil {
		cleanup()
		return err
	}
	l.Lock()
	old := l.cleanup
	l.handler = handler
	l.cleanup = cleanup
	l.Unlock()
	if old != nil {
		old()
	}
	log.Printf("%d available tools before ACL", len(ops))
	return nil
}

func serve(path string, c *Config) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	reload := make(chan os.Signal, 1)
	signal.Notify(reload, syscall.SIGHUP)
	defer signal.Stop(reload)
	var handler live
	if err := handler.install(ctx, c); err != nil {
		return err
	}
	defer func() { handler.cleanup() }()
	listener, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: &handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 45 * time.Second, IdleTimeout: 60 * time.Second}
	log.Printf("serving %s/mcp", listener.Addr())
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	for {
		select {
		case <-ctx.Done():
			stop, end := context.WithTimeout(context.Background(), 25*time.Second)
			defer end()
			return server.Shutdown(stop)
		case err := <-done:
			return err
		case <-reload:
			updated, e := loadConfig(path)
			if e == nil && updated.Listen != c.Listen {
				e = errors.New("address changes require restart")
			}
			if e == nil {
				e = handler.install(ctx, updated)
			}
			if e != nil {
				log.Printf("reload rejected, previous configuration retained: %v", e)
			}
		}
	}
}
