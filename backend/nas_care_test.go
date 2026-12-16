package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCareTestsAndAlerts(t *testing.T) {
	passed, failed := true, false
	var sm smartJSON
	sm.PowerOn = &struct {
		Hours int64 `json:"hours"`
	}{Hours: 500}
	sm.Log.Standard.Table = append(sm.Log.Standard.Table, struct {
		Type struct {
			String string `json:"string"`
		} `json:"type"`
		Status struct {
			String string `json:"string"`
			Passed *bool  `json:"passed"`
		} `json:"status"`
		Hours int64 `json:"lifetime_hours"`
	}{}, struct {
		Type struct {
			String string `json:"string"`
		} `json:"type"`
		Status struct {
			String string `json:"string"`
			Passed *bool  `json:"passed"`
		} `json:"status"`
		Hours int64 `json:"lifetime_hours"`
	}{})
	sm.Log.Standard.Table[0].Type.String, sm.Log.Standard.Table[0].Status.String, sm.Log.Standard.Table[0].Status.Passed, sm.Log.Standard.Table[0].Hours = "Short offline", "Completed: read failure", &failed, 498
	sm.Log.Standard.Table[1].Type.String, sm.Log.Standard.Table[1].Status.String, sm.Log.Standard.Table[1].Status.Passed, sm.Log.Standard.Table[1].Hours = "Extended offline", "Completed without error", &passed, 400
	now := time.Now()
	tests := testsFrom(sm, now)
	if len(tests) != 2 || tests[0].Kind != "Short" || tests[0].Passed || now.Unix()-tests[0].At != 2*3600 || tests[1].Kind != "Extended" {
		t.Fatalf("tests: %+v", tests)
	}
	state := t.TempDir()
	updateCare(state, func(c *careState) { c.Drive.Tests = tests; c.Updates.Reboot = true })
	b, _ := os.ReadFile(filepath.Join(state, careFile))
	keys := map[string]string{}
	for _, a := range careAlerts(b) {
		keys[a.Key] = a.Level
	}
	if keys["drive-test"] != "critical" || keys["updates-restart"] != "warning" {
		t.Errorf("alerts: %v", keys)
	}
	if driveTesting(state) {
		t.Error("no test running")
	}
	updateCare(state, func(c *careState) { c.Drive.Running, c.Drive.Until = "long", time.Now().Add(time.Hour).Unix() })
	if !driveTesting(state) {
		t.Error("a test running keeps the drive awake")
	}
}
