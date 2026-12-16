package main

import (
	"fmt"
	"os"
	"strings"
)

// V-alt's systemd units, by what they're for. The care jobs and the health check use these lists, and deploy.sh
// asks for them (vault units <group>), so a unit is named in one place.
var (
	// Services are always running and are restarted when V-alt is updated.
	Services = []string{"vault.service", "vault-links.service", "vault-home.service"}
	// Triggers start V-alt's jobs on a timer or when a file changes. All are on.
	Triggers = []string{"vault-health.timer", "vault-health.path", "vault-users.path", "vault-netdrives.path", "vault-netdrives.timer",
		"vault-backup.timer", "vault-care-drive-short.timer", "vault-care-drive-long.timer", "vault-care-sd-backup.timer", "vault-care-updates.timer"}
	// DriveChecks would mount the drive again, so they stop first while it's being let go.
	DriveChecks = []string{"vault-health.timer", "vault-health.path", "vault-backup.timer", "vault-care-sd-backup.timer", "vault-netdrives.timer"}
	// DriveWriters are everything that may be writing to the drive.
	DriveWriters = []string{"vault-backup.service", "vault-care@sd-backup.service", "vault-care@sd-auto.service", "vault-care@drive-short.service",
		"vault-care@drive-long.service", "vault-health.service", "vault-torrents.service", "vault-downloads.service", "vault@*.service",
		"vault-links.service", "vault.service"}
	// NeedDrive start once the drive is mounted.
	NeedDrive = []string{"vault-torrents.service", "vault-downloads.service", "vault-users.service", "vault-links.service"}
)

var unitGroups = map[string][]string{"services": Services, "triggers": Triggers, "drive-checks": DriveChecks,
	"drive-writers": DriveWriters, "need-drive": NeedDrive}

// UnitsMain prints a group's units, space-separated, for deploy.sh.
func UnitsMain(args []string) {
	if len(args) != 1 || unitGroups[args[0]] == nil {
		fmt.Fprintln(os.Stderr, "usage: vault units services|triggers|drive-checks|drive-writers|need-drive")
		os.Exit(2)
	}
	fmt.Println(strings.Join(unitGroups[args[0]], " "))
}

// with adds units to a list without changing it.
func with(list []string, more ...string) []string {
	return append(append([]string{}, list...), more...)
}
