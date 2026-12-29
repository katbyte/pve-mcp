package pve

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// UPID is a task's id read into its parts. PVE names every task by one, written UPID:node:pid:pstart:starttime:type:id:user: with the three numbers
// in hexadecimal; it is what a call that starts a task answers, and what every call about a task takes. This file is written by hand.
type UPID struct {
	// Node is the node the task runs on, which every call about the task is made to
	Node string
	// PID and PStart are the process that runs the task and when it started, in the node's clock ticks since it booted
	PID, PStart int64
	// Started is when the task started
	Started time.Time
	// Type is what kind of task it is: vzdump for a backup, qmstart for starting a virtual machine
	Type string
	// ID is what the task is about, often a guest's id; empty when it is about nothing in particular
	ID string
	// User is who started it: a user, or a token as user@realm!name
	User string
}

// ParseUPID reads a task's id. One that is not written as PVE writes them is an error that says so: a Proxmox Backup Server's has a field more.
func ParseUPID(s string) (UPID, error) {
	parts := strings.Split(s, ":")
	// UPID, node, pid, pstart, starttime, type, id, user, and the empty field after the last colon
	if len(parts) != 9 || parts[0] != "UPID" || parts[8] != "" {
		return UPID{}, fmt.Errorf("%q is not a PVE task id, which is UPID then its node, pid, pstart, starttime, type, id and user, each after a colon and with one at the end", s)
	}

	u := UPID{Node: parts[1], Type: parts[5], ID: parts[6], User: parts[7]}
	var started int64
	for _, n := range []struct {
		into *int64
		hex  string
	}{{&u.PID, parts[2]}, {&u.PStart, parts[3]}, {&started, parts[4]}} {
		v, err := strconv.ParseInt(n.hex, 16, 64)
		if err != nil {
			return UPID{}, fmt.Errorf("%q is not a PVE task id: %q is not a hexadecimal number", s, n.hex)
		}
		*n.into = v
	}
	if u.Node == "" {
		return UPID{}, fmt.Errorf("%q is not a PVE task id: it names no node", s)
	}
	u.Started = time.Unix(started, 0).UTC()

	return u, nil
}

// String is the task's id as PVE writes it.
func (u UPID) String() string {
	return fmt.Sprintf("UPID:%s:%08X:%08X:%08X:%s:%s:%s:", u.Node, u.PID, u.PStart, u.Started.Unix(), u.Type, u.ID, u.User)
}
