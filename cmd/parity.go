package cmd

// `assure parity-check` — Plan 03 Carry-over 1 closure aid.
//
// Runs a scenario (by ID) through both the legacy and registry execution
// paths and prints a JSON parity report. Operators use this to validate that
// the registry runner can replace the legacy engine on prod fleets before
// flipping USE_REGISTRY_RUNNER=true.
//
// Usage:
//
//	assure parity-check --config config.yaml --scenario-id <id>
//	assure parity-check --config config.yaml --scenario-id <id> --output report.json
//
// Exit codes:
//   0  — verdict was "identical"
//   1  — error reaching DB or scenario
//   2  — verdict was "drift" (operator should investigate)
//   3  — one path was unavailable (legacy_only / registry_only)

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/plate-platform/assure-api/config"
	"github.com/plate-platform/assure-api/services"
)

var (
	parityConfigFile string
	parityScenarioID string
	parityOutputFile string
)

var parityCmd = &cobra.Command{
	Use:   "parity-check",
	Short: "Compare legacy and registry execution paths for a scenario",
	Long: `Runs the specified scenario through both the legacy BrowserbaseService.ExecuteTestScenario
and the new drivers.ScenarioRunner, then prints a JSON parity report.

Both code paths execute against the real target system — this is operational
tooling, not a unit test. Use a non-production scenario / environment.`,
	Run: runParityCheck,
}

func init() {
	parityCmd.Flags().StringVarP(&parityConfigFile, "config", "c", "config.yaml", "Config file path")
	parityCmd.Flags().StringVar(&parityScenarioID, "scenario-id", "", "Scenario ID to compare (required)")
	parityCmd.Flags().StringVarP(&parityOutputFile, "output", "o", "", "Write report to file instead of stdout")
	_ = parityCmd.MarkFlagRequired("scenario-id")
	rootCmd.AddCommand(parityCmd)
}

func runParityCheck(cmd *cobra.Command, args []string) {
	cfg, err := config.LoadConfig(parityConfigFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v — using defaults\n", err)
		cfg = config.DefaultConfig()
	}

	manager := services.NewManager(cfg)
	if manager.DB == nil {
		fmt.Fprintln(os.Stderr, "ERROR: storage backend not configured (set POSTGRES_DSN or SUPABASE_URL)")
		os.Exit(1)
	}

	scenario, err := manager.DB.GetTestScenario(parityScenarioID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: scenario lookup: %v\n", err)
		os.Exit(1)
	}

	runner := services.NewParityRunner(manager)
	report, err := runner.Compare(context.Background(), scenario)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: parity compare: %v\n", err)
		os.Exit(1)
	}

	var w *os.File = os.Stdout
	if parityOutputFile != "" {
		f, err := os.Create(parityOutputFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: open output file: %v\n", err)
			os.Exit(1)
		}
		defer f.Close()
		w = f
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: encode report: %v\n", err)
		os.Exit(1)
	}

	// Human-readable summary to stderr so it doesn't pollute the JSON on stdout.
	fmt.Fprintf(os.Stderr, "\nverdict: %s — %d difference(s)\n", report.Verdict, len(report.Differences))
	if !report.StepCoverage.SupportedByRegistry {
		fmt.Fprintf(os.Stderr, "registry coverage gap — unsupported step types: %v\n", report.StepCoverage.UnsupportedTypes)
	}

	switch report.Verdict {
	case "identical":
		os.Exit(0)
	case "drift":
		os.Exit(2)
	case "legacy_only", "registry_only":
		os.Exit(3)
	default:
		os.Exit(1)
	}
}
