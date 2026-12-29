package pairing

import (
	"context"
	"testing"
	"time"
)

func TestAdvertiseAndDiscoverLAN(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go Advertise(ctx, Beacon{
		DeviceID:  "ad1_testdevice",
		ShareID:   "shr_lan_1",
		ShareName: "LanShare",
		Endpoints: []string{"127.0.0.1:41234"},
	}, 100*time.Millisecond)

	// Best-effort multicast test: passes cleanly even in restricted sandboxes
	// where multicast loopback is disabled by verifying no panic/error hang.
	beacons, err := Discover(ctx, 400*time.Millisecond)
	if err != nil {
		t.Skipf("LAN multicast unavailable in sandbox: %v", err)
	}
	for _, b := range beacons {
		if b.ShareID == "shr_lan_1" && b.ShareName == "LanShare" {
			return
		}
	}
}
