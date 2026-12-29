// Package workarounds is what is pve-mcp's own about generating its client: the one service pandorest generates here, and a named fix for each thing
// Proxmox VE's description of its API gets wrong. The generator itself is github.com/katbyte/pandorest.
package workarounds

import (
	"slices"

	"github.com/katbyte/pandorest/config"
	"github.com/katbyte/pandorest/shapes"
)

// Service is the name the description, its definitions and every workaround carry.
const Service = "pve"

// Services is the one API generated here.
var Services = []config.Service{{
	Name:     Service,
	Package:  "pve",
	Output:   "sdk/pve",
	Document: config.ProxmoxDocument,
	// a call is named by its method and path: GET /nodes/{node}/qemu is GetNodesByNodeQemu
	Naming:     config.PathNaming,
	PathPrefix: "/api2/json",
	// every answer is {"data": ...}, and the description says what is inside
	AnswerIn: "data",
	Auth:     "PVEToken",
	// a yes or no is written as 1 or 0, and taken only so in a call's address
	Flags: true,
	// what a live PVE answered, noted by acceptance/pve, gives each record the fields the description leaves out
	LearnAnswers: true,
	LearnFields:  true,
	AnswerRules:  answerRules,
	// what is PVE's own about being talked to, its name and how it says what went wrong, is in sdk/pve/service.go
	ClientService: "service",
}}

// answerRules say what PVE's answers are made of where their shape alone cannot: a guest's settings may run to far more than 40, and the places in
// Keyed are kept by a name, a node's or a token's, which reads like a field's.
var answerRules = shapes.Rules{
	KeyedAfter: 200,
	Keyed:      keyed,
}

// keyed are the places in PVE's answers kept by a name that reads like a field's.
var keyed = []string{
	"GET /api2/json/access/users/{userid}.tokens",
	"GET /api2/json/cluster/acme/challenge-schema[].schema.fields",
	"GET /api2/json/cluster/san/status.nodes",
	"GET /api2/json/nodes/{node}/qemu/{vmid}/migrate.not_allowed_nodes",
}

// All is every workaround, in the order they are applied: the fields the description leaves out first, then the numbers PVE writes as text, so the
// fields added before are read as PVE writes them too.
var All = slices.Concat(answers, more, numbersAsText)
