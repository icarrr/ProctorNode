package auth

import (
	"testing"
	"time"
)

func TestThrottle(t *testing.T) {
	clock := time.Unix(1000, 0)
	th := NewThrottle()
	th.Now = func() time.Time { return clock }

	for i := 1; i <= 4; i++ {
		if th.Fail("10.0.0.5") {
			t.Fatalf("locked after %d failures", i)
		}
	}
	if ok, _ := th.Allowed("10.0.0.5"); !ok {
		t.Fatal("blocked before the limit")
	}
	if !th.Fail("10.0.0.5") {
		t.Fatal("5th failure should lock")
	}
	ok, wait := th.Allowed("10.0.0.5")
	if ok || wait != 5*time.Minute {
		t.Fatalf("allowed=%v wait=%v", ok, wait)
	}
	if ok, _ := th.Allowed("10.0.0.6"); !ok {
		t.Fatal("other IPs must not be affected")
	}

	clock = clock.Add(5*time.Minute + time.Second)
	if ok, _ := th.Allowed("10.0.0.5"); !ok {
		t.Fatal("lockout should expire")
	}
}

func TestThrottleWindowAndSuccess(t *testing.T) {
	clock := time.Unix(1000, 0)
	th := NewThrottle()
	th.Now = func() time.Time { return clock }

	// Failures spread wider than the window never lock.
	for i := 0; i < 10; i++ {
		if th.Fail("ip") {
			t.Fatalf("locked by old failures at %d", i)
		}
		clock = clock.Add(2 * time.Minute)
	}
	// A success resets the count.
	for i := 0; i < 4; i++ {
		th.Fail("ip2")
	}
	th.Success("ip2")
	if th.Fail("ip2") {
		t.Fatal("success should reset failures")
	}
}
