package cmd_test

import (
	"bytes"
	"testing"

	"github.com/GoCodeAlone/modular/cmd/modcli/cmd"
	"github.com/stretchr/testify/assert"
)

func TestRootCommand(t *testing.T) {
	rootCmd := cmd.NewRootCommand()
	assert.NotNil(t, rootCmd)
	assert.Equal(t, "modcli", rootCmd.Use)

	// Ensure help doesn't panic
	buf := new(bytes.Buffer)
	rootCmd.SetOut(buf)
	rootCmd.SetArgs([]string{"--help"})
	err := rootCmd.Execute()
	assert.NoError(t, err)
	assert.Contains(t, buf.String(), "Modular CLI")
}

func TestGenerateCommand(t *testing.T) {
	genCmd := cmd.NewGenerateCommand()
	assert.NotNil(t, genCmd)
	assert.Equal(t, "generate", genCmd.Use)

	// Ensure help doesn't panic
	buf := new(bytes.Buffer)
	genCmd.SetOut(buf)
	genCmd.SetArgs([]string{"--help"})
	err := genCmd.Execute()
	assert.NoError(t, err)
	assert.Contains(t, buf.String(), "Generate modules, configurations, and other components")
}

func TestVersionInfo(t *testing.T) {
	version := cmd.PrintVersion()
	assert.Contains(t, version, "Modular CLI v")
}

// The public CLI uses Cobra's version template before the root Run function.
// Release qualification must test this exact user-facing behavior; build
// provenance is verified separately from the command's output.
func TestRootVersionOutput(t *testing.T) {
	oldVersion, oldCommit, oldDate, oldExit := cmd.Version, cmd.Commit, cmd.Date, cmd.OsExit
	t.Cleanup(func() {
		cmd.Version, cmd.Commit, cmd.Date, cmd.OsExit = oldVersion, oldCommit, oldDate, oldExit
	})
	cmd.Version, cmd.Commit, cmd.Date = "1.1.0", "signed-source-placeholder", "2026-12-26"
	cmd.OsExit = func(int) { t.Error("unexpected process exit during version command") }

	root := cmd.NewRootCommand()
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&output)
	root.SetArgs([]string{"--version"})
	assert.NoError(t, root.Execute())
	assert.Equal(t, "modcli version 1.1.0\n", output.String())
}
