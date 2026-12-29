package tools

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// certificateDays is how near its end a certificate a node serves is reported. PVE renews one from Let's Encrypt at 30 days, so one past 21 is one
// it failed to renew.
const certificateDays = 21

// wornPercent is how little life an SSD may have left, in per cent, before it is reported.
const wornPercent = 10

// pveServices are PVE's own services, each of which a node needs running to play its part; corosync only in a cluster.
var pveServices = []string{"pve-cluster", "pvedaemon", "pveproxy", "pvestatd", "pvescheduler", "pve-ha-crm", "pve-ha-lrm", "corosync"}

// healthyDisk is what a disk's own check says when it is well, or cannot say.
var healthyDisk = []string{"", "PASSED", "OK", "UNKNOWN"}

// nodeHealth adds what is wrong with a node that is up: a certificate it serves at or near its end, one of PVE's services not running, a disk
// failing or worn out, a ZFS pool not well, and updates waiting.
func nodeHealth(ctx context.Context, r *registry, f *findings, node string, clustered bool) error {
	certs, err := certificates(ctx, r, node)
	if err != nil {
		return err
	}
	for _, c := range certs {
		switch {
		case c.DaysLeft < 0:
			f.add(critical, "certificate_expired", "node", node, node, fmt.Sprintf("node %s's certificate for %s ran out on %s: clients that check it refuse to connect; node_certificate_list shows it", node, c.Subject, c.NotAfter))
		case c.DaysLeft <= certificateDays:
			f.add(warning, "certificate_expiring", "node", node, node, fmt.Sprintf("node %s's certificate for %s runs out in %d days, on %s", node, c.Subject, c.DaysLeft, c.NotAfter))
		}
	}

	running, err := services(ctx, r, node)
	if err != nil {
		return err
	}
	for _, s := range running {
		if slices.Contains(pveServices, s.Service) && (s.Service != "corosync" || clustered) && s.UnitState == "enabled" && !s.Running {
			f.add(warning, "service_down", "node", node, node, fmt.Sprintf("node %s's %s is not running (%s): node_service_control starts it, and node_journal with unit %s says why it stopped", node, s.Service, s.State, s.Service))
		}
	}

	drives, err := disks(ctx, r, node)
	if err != nil {
		return err
	}
	for _, d := range drives {
		wear, worn := strconv.Atoi(d.Wear)
		switch {
		case !slices.Contains(healthyDisk, strings.ToUpper(d.Health)):
			f.add(critical, "disk_failing", "node", node, node, fmt.Sprintf("node %s's disk %s (%s) fails its own check (%s): what is on it is at risk; node_disk_list with disk %s gives its report", node, d.Disk, d.Model, d.Health, d.Disk))
		case worn == nil && wear <= wornPercent:
			f.add(warning, "disk_worn", "node", node, node, fmt.Sprintf("node %s's SSD %s (%s) has %d%% of its life left", node, d.Disk, d.Model, wear))
		}
	}

	pools, err := zfsPools(ctx, r, node)
	if err != nil {
		return err
	}
	for _, p := range pools {
		if p.Health != "ONLINE" {
			f.add(critical, "pool_degraded", "node", node, node, fmt.Sprintf("node %s's ZFS pool %s is %s: a disk of it is gone or failing, and another loss may lose what it holds", node, p.Name, p.Health))
		}
	}

	var updates []struct {
		Package string `json:"Package"`
	}
	if err := readCall(ctx, r.pve, nodeAt(node)+"/apt/update", &updates); err != nil {
		return fmt.Errorf("listing %s's updates: %w", node, err)
	}
	if len(updates) > 0 {
		f.add(notice, "updates_waiting", "node", node, node, fmt.Sprintf("node %s has %d package updates waiting, as of when it last looked: node_updates lists them", node, len(updates)))
	}

	return nil
}
