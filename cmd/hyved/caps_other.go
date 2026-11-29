//go:build !linux

package main

func dropAmbientCapabilities() error {
	return nil
}

func restrictUmask() {}
