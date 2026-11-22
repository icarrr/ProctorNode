package discovery

import (
	"net"
	"testing"
)

func TestParse(t *testing.T) {
	from := &net.UDPAddr{IP: net.ParseIP("192.168.10.10"), Port: 50000}

	f, err := parse([]byte(`{"service":"proctornode-console","version":1,"scheme":"https","port":8443,"fingerprint":"ab:cd"}`), from)
	if err != nil {
		t.Fatal(err)
	}
	if f.URL != "https://192.168.10.10:8443" || f.Fingerprint != "ab:cd" {
		t.Fatalf("got %+v", f)
	}

	bad := []string{
		`not json`,
		`{"service":"other","scheme":"https","port":8443}`,
		`{"service":"proctornode-console","scheme":"ftp","port":8443}`,
		`{"service":"proctornode-console","scheme":"https","port":0}`,
	}
	for _, b := range bad {
		if _, err := parse([]byte(b), from); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
}

func TestBroadcastAddrsIncludesLimited(t *testing.T) {
	addrs := broadcastAddrs()
	if len(addrs) == 0 || !addrs[0].Equal(net.IPv4bcast) {
		t.Fatalf("got %v", addrs)
	}
}
