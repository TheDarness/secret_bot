//go:build !linux

package main

import "errors"

var errUnsupported = errors.New("перевірка недоступна на цій ОС (потрібен Linux /proc)")

func rssKiB(pid int) (cur, peak int64)             { return -1, -1 }
func listeningSockets(pid int) (int, error)        { return 0, errUnsupported }
func countInMemory(pid int, m []byte) (int, error) { return 0, errUnsupported }
