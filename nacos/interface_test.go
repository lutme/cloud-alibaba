// Copyright 2026-present lutme. All rights reserved.
// Use of this source code is governed by a MIT style
// license that can be found in the LICENSE file.

package nacos

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/nacos-group/nacos-sdk-go/v2/common/constant"
)

func TestLocalInterfaceSelection(t *testing.T) {
	servers := []constant.ServerConfig{{IpAddr: "127.0.0.1", Port: 8848}}
	ip, err := localIP(t.Context(), servers)
	if err != nil || !net.ParseIP(ip).IsLoopback() {
		t.Fatal(ip, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := localIP(ctx, servers); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := localIP(t.Context(), nil); err == nil {
		t.Fatal("no seeds")
	}
}
