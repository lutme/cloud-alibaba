// Copyright 2026-present lutme. All rights reserved.
// Use of this source code is governed by a MIT style
// license that can be found in the LICENSE file.

package seata

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gblgo/contrib/database"
	"github.com/gblgo/gbl/boot"
	"github.com/gblgo/gbl/requestscope"
	"seata.apache.org/seata-go/v2/pkg/saga/runtime"
	"seata.apache.org/seata-go/v2/pkg/saga/statemachine/engine/core"
	"seata.apache.org/seata-go/v2/pkg/tm"
)

type brokenSubscription struct{}

func TestSagaRecoveryRequiresEngineAndXID(t *testing.T) {
	old := active.Swap(nil)
	defer active.Store(old)
	if _, err := CompensateSaga("order", nil); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if _, err := ForwardSaga("order", nil); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	report := new(reportingTemplate)
	state := new(reportState)
	ctx := context.WithValue(t.Context(), reportKey{}, state)
	for _, tx := range []*tm.GlobalTransaction{nil, {}} {
		if err := report.ReportTransaction(ctx, tx); !errors.Is(err, ErrMissingXId) || state.attempted.Load() {
			t.Fatal("invalid XID must fail before RPC", err)
		}
	}
}

func (brokenSubscription) Unsubscribe() { panic("SDK failure") }

func TestCloseAfterRegistryFailure(t *testing.T) {
	s := &service{subscription: brokenSubscription{}}
	s.engine = new(core.ProcessCtrlStateMachineEngine)
	previous := runtime.GetEngine()
	defer runtime.SetEngine(previous)
	runtime.SetEngine(s.engine)
	if !active.CompareAndSwap(nil, s) {
		t.Fatal("unexpected active service")
	}
	defer active.CompareAndSwap(s, nil)
	if err := s.close(t.Context()); err == nil {
		t.Error("missing unsubscribe error")
	}
	if active.Load() != nil || runtime.GetEngine() != nil || !s.stopped {
		t.Fatal("closed service still active")
	}
}

func TestXIDPropagation(t *testing.T) {
	const xid = "coordinator:21"
	for _, tc := range []struct {
		accept bool
		ids    []string
		want   string
	}{
		{true, []string{xid}, xid}, {false, []string{xid}, ""}, {true, []string{xid, xid}, ""}, {true, []string{"a,b"}, ""}, {true, []string{strings.Repeat("a", 129)}, ""},
	} {
		s := &service{opts: options{AcceptXId: tc.accept, Participants: []string{"stock"}}}
		in := &boot.HTTP{Context: t.Context(), Header: make(http.Header)}
		for _, v := range tc.ids {
			in.Header.Add(Header, v)
		}
		s.propagate(in)
		if got := tm.GetXID(in.Context); got != tc.want || (in.Context.Value(database.GlobalTxKey{}) != nil) != (tc.want != "") {
			t.Fatalf("%v XID=%q", tc, got)
		}
		requestscope.Snapshot{}.RunRequest(func() context.Context { return in.Context }, func() {
			if XId() != tc.want {
				t.Error("lost request XID")
			}
		})
		for _, name := range []string{"stock", "other"} {
			out := &boot.HTTP{Context: in.Context, Client: true, Service: name, Header: make(http.Header)}
			s.propagate(out)
			want := tc.want
			if name != "stock" {
				want = ""
			}
			if out.Header.Get(Header) != want {
				t.Errorf("XID for %s = %q", name, out.Header.Get(Header))
			}
		}
	}
}

func TestSeataModesAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		mode, driver string
		ok           bool
	}{
		{"at", "mysql", true}, {"AT", "pgx", true}, {"xa", "mysql", true}, {"XA", "pgx", true}, {"tcc", "sqlite3", true}, {"saga", "pgx", true}, {"bad", "mysql", false}, {"xa", "sqlite3", false},
	} {
		if name, err := sqlDriver(tc.mode, tc.driver); (err == nil) != tc.ok || tc.ok && name == "" {
			t.Errorf("%v -> %q %v", tc, name, err)
		}
	}
	for _, o := range []options{{Mode: "at", shared: true, MySQLDSN: "x"}, {Mode: "xa", PostgresDSN: "x", MySQLDSN: "y"}, {Mode: "saga"}, {Mode: "saga", AcceptXId: true, SagaResources: []string{"x"}}, {Mode: "at", SagaResources: []string{"x"}}} {
		if err := o.validateMode(); err == nil {
			t.Errorf("accepted %+v", o)
		}
	}
	c, err := component(options{Config: "unused", Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(c.Start(ctx), context.Canceled) || !errors.Is(c.Check(ctx), ErrUnavailable) {
		t.Fatal("canceled start")
	}
	if err := c.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := DB(); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if err := Global("tx", func() error { return nil }); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
}

func TestSagaOperationChecks(t *testing.T) {
	s := &service{opts: options{Mode: "saga", Timeout: time.Second}}
	s.engine = new(core.ProcessCtrlStateMachineEngine)
	if !active.CompareAndSwap(nil, s) {
		t.Fatal("unexpected active service")
	}
	defer active.CompareAndSwap(s, nil)
	op := func(context.Context, *core.ProcessCtrlStateMachineEngine) (SagaInstance, error) { return nil, nil }
	if _, err := runSaga("start", "payment", op); !errors.Is(err, ErrOutcome) {
		t.Fatalf("ambiguous result: %v", err)
	}
	if _, err := runSaga("start", " ", op); err == nil {
		t.Fatal("accepted empty workflow")
	}
	if _, err := DB(); !errors.Is(err, ErrNoDataSource) {
		t.Fatal(err)
	}
	if err := Global("bad", func() error { return nil }); err == nil {
		t.Fatal("ordinary global transaction in saga mode")
	}
}
