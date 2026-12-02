//go:build !windows

package main

import (
	"fmt"
	"os/user"
)

var inServiceHelper = false

func onDesktop(f func())             { f() }
func requestFromService(line string) {}
func runService()                    { fmt.Println("'service' is only used on Windows") }
func runSessionHelper()              { fmt.Println("'session' is only used on Windows") }

func consoleUserName() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return ""
}
