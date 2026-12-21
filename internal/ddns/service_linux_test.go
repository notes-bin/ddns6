//go:build linux

package ddns

import (
	"context"
	"testing"
	"time"
)

// TestStartTrigger_InvalidIface 验证非法接口名时回退为仅 interval 轮询。
func TestStartTrigger_InvalidIface(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	ch := startTrigger(ctx, 15*time.Millisecond, "ddns6-iface-does-not-exist")
	select {
	case <-ch:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("非法接口名后仍应保留 interval 轮询触发")
	}
}
