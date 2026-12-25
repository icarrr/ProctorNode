//go:build !windows

package platform

type noWebPolicy struct{}

var systemWebPolicy WebPolicy = noWebPolicy{}

func (noWebPolicy) Set(block, allow []string) (bool, error) { return false, nil }
