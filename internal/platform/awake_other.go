//go:build !windows && !linux

package platform

func keepAwakeSupported() bool { return false }

type noAwake struct{}

var systemAwake KeepAwake = noAwake{}

func (noAwake) Set(bool) error { return ErrUnsupported }
func (noAwake) Held() bool     { return false }
