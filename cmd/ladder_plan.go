package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"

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
	PlanInput *ladderPlanInputJSON `json:"plan_input"`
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

type ladderPlanInputJSON struct {
	Target   *string                   `json:"target"`
	Result   *ladderAllocateResJSON    `json:"result"`
	Tranches *ladderTrancheResultJSON  `json:"tranches"`
	Scope    ladder.ScopeDTO           `json:"scope"`
	Now      string                    `json:"now"`
	Baseline ladder.BaselineSummaryDTO `json:"baseline"`
}

type ladderAllocateResJSON struct {
	NetExistingUSDPerHour *string                   `json:"net_existing_usd_per_hour"`
	Allocations           []ladderAllocJSON         `json:"allocations"`
	Reshapes              []ladder.PlannedActionDTO `json:"reshapes"`
	Holds                 []ladder.PlannedActionDTO `json:"holds"`
}

type ladderAllocJSON struct {
	Layer                        string   `json:"layer"`
	Family                       string   `json:"family"`
	GapUSDPerHour                *string  `json:"gap_usd_per_hour"`
	OnDemandEquivalentUSDPerHour *string  `json:"on_demand_equivalent_usd_per_hour"`
	Rate                         *string  `json:"rate"`
	Rationale                    string   `json:"rationale"`
	DataSources                  []string `json:"data_sources"`
}

type ladderTrancheResultJSON struct {
	Tranches []ladder.TrancheDTO       `json:"tranches"`
	Holds    []ladder.PlannedActionDTO `json:"holds"`
}

func parseOptionalRat(name string, raw *string) (*big.Rat, error) {
	if raw == nil {
		return nil, nil
	}
	r, ok := new(big.Rat).SetString(*raw)
	if !ok {
		return nil, fmt.Errorf("%s: invalid rational %q", name, *raw)
	}
	return r, nil
}

func parseBoundedRat(name string, raw *string, ok func(*big.Rat) bool, want string) (*big.Rat, error) {
	r, err := parseOptionalRat(name, raw)
	if err != nil || r == nil {
		return nil, err
	}
	if !ok(r) {
		return nil, fmt.Errorf("%s must be %s, got %s", name, want, *raw)
	}
	return r, nil
}

func parseNonNegRat(name string, raw *string) (*big.Rat, error) {
	r, err := parseOptionalRat(name, raw)
	if err != nil || r == nil {
		return nil, err
	}
	if r.Sign() < 0 {
		return nil, fmt.Errorf("%s must be >= 0, got %s", name, *raw)
	}
	return r, nil
}

func parseNonNegFloatPtr(name string, raw *string) (*float64, error) {
	r, err := parseNonNegRat(name, raw)
	if err != nil || r == nil {
		return nil, err
	}
	f, _ := r.Float64()
	if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return nil, fmt.Errorf("%s must be a finite number >= 0, got %s", name, *raw)
	}
	return &f, nil
}

func parseStableByFamily(raw map[string]string) (map[string]float64, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make(map[string]float64, len(raw))
	for k, v := range raw {
		if strings.TrimSpace(k) == "" {
			return nil, errors.New("baseline.stable_usd_per_hour_by_family contains empty family key")
		}
		valCopy := v
		f, err := parseNonNegFloatPtr("baseline.stable_usd_per_hour_by_family["+k+"]", &valCopy)
		if err != nil {
			return nil, err
		}
		out[k] = *f
	}
	return out, nil
}

func validateBaselineMeta(b ladder.BaselineSummaryDTO) error {
	if math.IsNaN(b.Percentile) || math.IsInf(b.Percentile, 0) || b.Percentile < 0 || b.Percentile > 100 {
		return fmt.Errorf("baseline.percentile %g must be finite and in [0, 100]", b.Percentile)
	}
	if b.LookbackDays < 0 {
		return fmt.Errorf("baseline.lookback_days %d must be >= 0", b.LookbackDays)
	}
	return nil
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
	in, err := f.PlanInput.toPlanInput()
	if err != nil {
		return nil, nil, err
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

func (p *ladderPlanInputJSON) toPlanInput() (*ladder.PlanInput, error) {
	now, err := time.Parse(time.RFC3339Nano, p.Now)
	if err != nil {
		return nil, fmt.Errorf("plan_input.now: %w", err)
	}
	if baseErr := validateBaselineMeta(p.Baseline); baseErr != nil {
		return nil, baseErr
	}
	target, err := parseNonNegRat("plan_input.target", p.Target)
	if err != nil {
		return nil, err
	}
	lw, err := parseNonNegFloatPtr("baseline.low_water_usd_per_hour", p.Baseline.LowWaterUSDPerHour)
	if err != nil {
		return nil, err
	}
	st, err := parseNonNegFloatPtr("baseline.stable_usd_per_hour", p.Baseline.StableUSDPerHour)
	if err != nil {
		return nil, err
	}
	byFamily, err := parseStableByFamily(p.Baseline.StableUSDPerHourByFamily)
	if err != nil {
		return nil, err
	}
	res, err := p.Result.toAllocateResult()
	if err != nil {
		return nil, err
	}
	tr, err := p.Tranches.toTrancheResult()
	if err != nil {
		return nil, err
	}
	return &ladder.PlanInput{
		Scope: ladder.Scope{Provider: common.ProviderType(p.Scope.Provider), AccountID: p.Scope.AccountID},
		Now:   now, Target: target, Result: res, Tranches: tr,
		Baseline: ladder.UsageBaseline{
			Basis: ladder.BaselineBasis(p.Baseline.Basis), LookbackDays: p.Baseline.LookbackDays,
			Percentile: p.Baseline.Percentile, LowWaterUSDPerHour: lw, StableUSDPerHour: st,
			StableUSDPerHourByFamily: byFamily,
		},
	}, nil
}

func (r *ladderAllocateResJSON) toAllocateResult() (*ladder.AllocateResult, error) {
	if r == nil {
		return nil, errors.New("plan_input.result is required")
	}
	netEx, err := parseNonNegRat("plan_input.result.net_existing_usd_per_hour", r.NetExistingUSDPerHour)
	if err != nil {
		return nil, err
	}
	allocs := make([]ladder.Allocation, 0, len(r.Allocations))
	for i, a := range r.Allocations {
		if a.GapUSDPerHour == nil {
			return nil, fmt.Errorf("allocations[%d].gap_usd_per_hour is required", i)
		}
		gap, gErr := parseBoundedRat(fmt.Sprintf("allocations[%d].gap_usd_per_hour", i), a.GapUSDPerHour, func(r *big.Rat) bool { return r.Sign() > 0 }, "> 0")
		od, oErr := parseBoundedRat(fmt.Sprintf("allocations[%d].on_demand_equivalent_usd_per_hour", i), a.OnDemandEquivalentUSDPerHour, func(r *big.Rat) bool { return r.Sign() >= 0 }, ">= 0")
		rate, rErr := parseBoundedRat(fmt.Sprintf("allocations[%d].rate", i), a.Rate, func(r *big.Rat) bool { return r.Sign() > 0 && r.Cmp(big.NewRat(1, 1)) <= 0 }, "in (0, 1]")
		if joinErr := errors.Join(gErr, oErr, rErr); joinErr != nil {
			return nil, joinErr
		}
		allocs = append(allocs, ladder.Allocation{
			Layer: ladder.LayerType(a.Layer), Family: a.Family,
			GapUSDPerHour: gap, OnDemandEquivalentUSDPerHour: od, Rate: rate,
			Rationale: a.Rationale, DataSources: a.DataSources,
		})
	}
	reshapes, err := convertLadderActions("reshapes", r.Reshapes)
	if err != nil {
		return nil, err
	}
	holds, err := convertLadderActions("holds", r.Holds)
	if err != nil {
		return nil, err
	}
	return &ladder.AllocateResult{NetExistingUSDPerHour: netEx, Allocations: allocs, Reshapes: reshapes, Holds: holds}, nil
}

func convertLadderActions(kind string, src []ladder.PlannedActionDTO) ([]ladder.PlannedAction, error) {
	out := make([]ladder.PlannedAction, 0, len(src))
	for i := range src {
		a := &src[i]
		amt, err := parseOptionalRat(fmt.Sprintf("%s[%d].amount_usd_per_hour", kind, i), a.AmountUSDPerHour)
		if err != nil {
			return nil, err
		}
		out = append(out, ladder.PlannedAction{
			Action: ladder.ActionType(a.Action), Layer: ladder.LayerType(a.Layer), Family: a.Family,
			AmountUSDPerHour: amt, Term: ladder.Term(a.Term), PaymentOption: ladder.PaymentOption(a.PaymentOption),
			Rationale: a.Rationale, DataSources: a.DataSources,
		})
	}
	return out, nil
}

func (t *ladderTrancheResultJSON) toTrancheResult() (*ladder.TrancheResult, error) {
	if t == nil {
		return nil, errors.New("plan_input.tranches is required")
	}
	tranches := make([]ladder.Tranche, 0, len(t.Tranches))
	for i := range t.Tranches {
		tr := &t.Tranches[i]
		fireAfter, err := time.Parse(time.RFC3339Nano, tr.FireAfter)
		if err != nil {
			return nil, fmt.Errorf("tranches[%d].fire_after: %w", i, err)
		}
		var firedAt *time.Time
		if tr.FiredAt != nil {
			ts, fErr := time.Parse(time.RFC3339Nano, *tr.FiredAt)
			if fErr != nil {
				return nil, fmt.Errorf("tranches[%d].fired_at: %w", i, fErr)
			}
			firedAt = &ts
		}
		status, sErr := ladder.ParseTrancheStatus(tr.Status)
		if sErr != nil {
			return nil, fmt.Errorf("tranches[%d].status: %w", i, sErr)
		}
		rate := ""
		if tr.CommitmentRate != nil {
			rate = *tr.CommitmentRate
		}
		tranches = append(tranches, ladder.Tranche{
			ID: tr.ID, RunID: tr.RunID, StepIndex: tr.StepIndex, Status: status,
			FireAfter: fireAfter, FiredAt: firedAt, AmountUSDPerHour: tr.AmountUSDPerHour, Layer: ladder.LayerType(tr.Layer),
			Family: tr.Family, Term: ladder.Term(tr.Term), PaymentOption: ladder.PaymentOption(tr.PaymentOption), CommitmentRate: rate,
		})
	}
	holds, err := convertLadderActions("tranches.holds", t.Holds)
	if err != nil {
		return nil, err
	}
	return &ladder.TrancheResult{Tranches: tranches, Holds: holds}, nil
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
