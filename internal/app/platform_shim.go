package app

import "runtime"

func runtimeGOOSArch() string { return runtime.GOOS + "/" + runtime.GOARCH }
