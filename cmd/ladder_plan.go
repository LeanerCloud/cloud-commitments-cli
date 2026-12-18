package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/LeanerCloud/cloud-commitments-go/pkg/ladder"
	"github.com/spf13/cobra"
)

const maxLadderInputBytes = 1 << 20

var ladderPlanCmd = &cobra.Command{
	Use: "plan", Short: "Build and validate a ladder plan from JSON input",
	Args: cobra.NoArgs, SilenceUsage: true, SilenceErrors: true, RunE: runLadderPlan,
}

func init() {
	ladderCmd := &cobra.Command{Use: "ladder", Short: "Offline commitment laddering commands"}
	ladderPlanCmd.Flags().String("input-json", "", "Path to JSON input containing config and plan_input (required)")
	ladderPlanCmd.Flags().String("format", "table", "Output format: table or json")
	ladderCmd.AddCommand(ladderPlanCmd)
	rootCmd.AddCommand(ladderCmd)
}

func runLadderPlan(cmd *cobra.Command, _ []string) error {
	format, err := cmd.Flags().GetString("format")
	if err != nil {
		return err
	}
	if format != "table" && format != "json" {
		return errors.New("--format must be table or json")
	}
	inputPath, err := cmd.Flags().GetString("input-json")
	if err != nil {
		return err
	}
	file, err := readLadderPlanFile(inputPath)
	if err != nil {
		return err
	}
	cfg, in, err := file.toDomain()
	if err != nil {
		return err
	}
	plan, err := ladder.BuildPlan(in)
	if err != nil {
		return err
	}
	if capErr := plan.ValidateRunCaps(cfg); capErr != nil {
		return capErr
	}
	dto, err := ladder.BuildPlanDTO(plan)
	if err != nil {
		return err
	}
	return writeLadderPlanOutput(cmd.OutOrStdout(), dto, format)
}

func readLadderPlanFile(rawPath string) (*ladderPlanFile, error) {
	if strings.TrimSpace(rawPath) == "" {
		return nil, errors.New("--input-json is required")
	}
	cleanPath := filepath.Clean(rawPath)
	info, err := os.Stat(cleanPath)
	if err != nil {
		return nil, fmt.Errorf("cannot access --input-json path: %w", err)
	}
	if info.IsDir() {
		return nil, errors.New("--input-json must be a file, not a directory")
	}
	// #nosec G304 G703 -- cleanPath is an operator-supplied local file path validated above
	f, err := os.Open(cleanPath)
	if err != nil {
		return nil, fmt.Errorf("opening --input-json: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxLadderInputBytes+1))
	if err != nil || len(data) > maxLadderInputBytes {
		return nil, errors.New("--input-json could not be read within the 1 MiB limit")
	}
	var out ladderPlanFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("invalid --input-json: %w", err)
	}
	var trailing any
	if dec.Decode(&trailing) != io.EOF {
		return nil, errors.New("invalid --input-json: unexpected trailing data")
	}
	return &out, nil
}

type ladderPlanFile struct {
	Config    *ladderConfigJSON    `json:"config"`
	PlanInput *ladder.PlanInputDTO `json:"plan_input"`
}

type ladderConfigJSON struct {
	Scope                         ladder.ScopeDTO     `json:"scope"`
	Mode                          string              `json:"mode"`
	Cadence                       string              `json:"cadence"`
	MaxHourlyCommitPerRun         *float64            `json:"max_hourly_commit_per_run"`
	Ramp                          ladder.RampSchedule `json:"ramp"`
	TargetCoveragePct             float64             `json:"target_coverage_pct"`
	BufferFraction                float64             `json:"buffer_fraction"`
	BaselinePercentile            float64             `json:"baseline_percentile"`
	LookbackDays                  int                 `json:"lookback_days"`
	MaxActionsPerRun              int                 `json:"max_actions_per_run"`
	BufferUtilizationThresholdPct float64             `json:"buffer_utilization_threshold_pct"`
}

func (f *ladderPlanFile) toDomain() (*ladder.LadderConfig, *ladder.PlanInput, error) {
	if f.Config == nil || f.PlanInput == nil {
		return nil, nil, errors.New("input JSON must include config and plan_input")
	}
	cfg := &ladder.LadderConfig{
		Scope: ladder.Scope{Provider: common.ProviderType(f.Config.Scope.Provider), AccountID: f.Config.Scope.AccountID},
		Mode:  ladder.LadderMode(f.Config.Mode), Cadence: ladder.LadderCadence(f.Config.Cadence),
		MaxHourlyCommitPerRun: f.Config.MaxHourlyCommitPerRun, Ramp: f.Config.Ramp,
		TargetCoveragePct: f.Config.TargetCoveragePct, BufferFraction: f.Config.BufferFraction,
		BaselinePercentile: f.Config.BaselinePercentile, LookbackDays: f.Config.LookbackDays,
		MaxActionsPerRun: f.Config.MaxActionsPerRun, BufferUtilizationThresholdPct: f.Config.BufferUtilizationThresholdPct,
	}
	in, err := f.PlanInput.ToPlanInput()
	if err != nil {
		return nil, nil, fmt.Errorf("plan_input: %w", err)
	}
	if cfgErr := cfg.Validate(); cfgErr != nil {
		return nil, nil, fmt.Errorf("config: %w", cfgErr)
	}
	if cfg.Scope != in.Scope {
		return nil, nil, fmt.Errorf("plan_input.scope (%s/%s) does not match config.scope (%s/%s)",
			in.Scope.Provider, in.Scope.AccountID, cfg.Scope.Provider, cfg.Scope.AccountID)
	}
	return cfg, in, nil
}

func writeLadderPlanOutput(w io.Writer, dto *ladder.PlanSummaryDTO, format string) error {
	if format == "json" {
		body, err := json.MarshalIndent(dto, "", "  ")
		if err != nil {
			return err
		}
		_, err = w.Write(append(body, '\n'))
		return err
	}
	var b bytes.Buffer
	p := func(f string, a ...any) { _, _ = fmt.Fprintf(&b, f+"\n", a...) }
	p("Ladder plan (%s / %s)   Generated: %s", dto.Scope.Provider, archeraSanitize(dto.Scope.AccountID), dto.GeneratedAt)
	p("Target: %s   Existing: %s   Gap: %s   No-op: %t",
		archeraStr(dto.TargetUSDPerHour), archeraStr(dto.ExistingUSDPerHour), archeraStr(dto.GapUSDPerHour), dto.IsNoOp)
	p("Immediate purchase: %s USD/hr   Total planned: %s USD/hr",
		dto.ImmediatePurchaseUSDPerHour, dto.TotalPlannedUSDPerHour)
	for i := range dto.LayerSummaries {
		ls := &dto.LayerSummaries[i]
		p("Layer %s: immediate %s, scheduled %s, total %s (tranches %d, holds %d, reshape %t)",
			archeraSanitize(ls.Layer), ls.ImmediatePurchaseUSDPerHour,
			ls.ScheduledTranchesUSDPerHour, ls.TotalPlannedUSDPerHour, ls.TrancheCount, ls.HoldCount, ls.ReshapeRecommended)
	}
	for i := range dto.Actions {
		a := &dto.Actions[i]
		p("Action %s (%s): amount %s, rationale: %s",
			a.Action, archeraSanitize(a.Layer), archeraStr(a.AmountUSDPerHour), archeraSanitize(a.Rationale))
	}
	_, err := w.Write(b.Bytes())
	return err
}
