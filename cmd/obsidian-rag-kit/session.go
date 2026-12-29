package main

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/jtprogru/obsidian-rag-kit/internal/coverage"
	"github.com/jtprogru/obsidian-rag-kit/internal/engine"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type syncStatus struct {
	State       string `json:"state"`
	LastSuccess string `json:"last_success,omitempty"`
	Warning     string `json:"warning,omitempty"`
}

type sessionWatcher struct{ atomic.Pointer[syncStatus] }

func (w *sessionWatcher) warning() string {
	if w == nil {
		return ""
	}
	return w.Load().Warning
}

// The process owns the writer, never an MCP request. EOF must release it too.
func runSession(ctx context.Context, c coverage.Config, scope string, transport mcp.Transport) error {
	if err := engine.Check(ctx, c); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	var w sessionWatcher
	w.Store(&syncStatus{State: "starting", Warning: "Первая сверка ещё не завершена."})
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.watch(ctx, c)
	}()
	err := server(c, scope, &w).Run(ctx, transport)
	cancel()
	<-done
	return err
}

func (w *sessionWatcher) watch(ctx context.Context, c coverage.Config) {
	for ctx.Err() == nil {
		err := engine.Write(ctx, c, false, true, func(engine.Stats) error {
			w.Store(&syncStatus{State: "watching", LastSuccess: time.Now().UTC().Format(time.RFC3339)})
			return nil
		})
		if ctx.Err() != nil {
			return
		}
		status := syncStatus{LastSuccess: w.Load().LastSuccess}
		if errors.Is(err, engine.ErrBusy) {
			status.State = "standby"
			status.Warning = "Каталог занят другим писателем. Актуальность индекса не подтверждена."
		} else {
			status.State = "error"
			status.Warning = "Индекс может быть устаревшим: " + safe(err).Error()
		}
		w.Store(&status)
		select {
		case <-ctx.Done():
			return
		case <-time.After(max(c.SyncInterval, time.Second)):
		}
	}
}
