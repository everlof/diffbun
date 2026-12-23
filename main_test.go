package main

import (
	"os"
	"testing"
)

// Git as it comes: fixtures are made and read without the settings of whoever runs the tests, and without the upkeep
// that a commit starts, which still writes to a repository when its test removes it.
func TestMain(m *testing.M) {
	for name, value := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_COUNT": "2",
		"GIT_CONFIG_KEY_0": "maintenance.auto", "GIT_CONFIG_VALUE_0": "false", "GIT_CONFIG_KEY_1": "gc.auto", "GIT_CONFIG_VALUE_1": "0",
	} {
		os.Setenv(name, value)
	}
	os.Exit(m.Run())
}
