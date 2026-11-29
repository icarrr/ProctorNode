//go:build !desktop

// Without the desktop tag this package builds a stub, so CGO-free builds,
// vet and tests never need the webview toolchain.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "proctornode-desktop must be built with CGO and -tags desktop (see `make desktop`)")
	os.Exit(1)
}
