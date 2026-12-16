// Package nas looks after the machine: its drives, its SD card, its updates, and what needs the owner's attention.
package main

// Alert is something on the NAS that needs the owner's attention, shown on the NAS page and sent to their phone.
type Alert struct {
	Key       string `json:"key"`
	Level     string `json:"level"` // warning or critical
	Title     string `json:"title"`
	Detail    string `json:"detail"`
	Since     int64  `json:"since"`
	AfterSeen int    `json:"-"`
}
