package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"time"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/insurance"
	"github.com/spf13/cobra"
)

const platformLadderMaxPages = 20

func init() {
	group := &cobra.Command{Use: "platform-ladder", Short: "Inspect platform commitment ladder configs, runs, and tranches"}
	configsCmd := &cobra.Command{Use: "configs", Short: "List saved platform ladder configurations", Args: cobra.NoArgs, SilenceUsage: true, SilenceErrors: true, RunE: runPlatformLadderConfigs}
	runsCmd := &cobra.Command{Use: "runs", Short: "List platform ladder runs for an account", Args: cobra.NoArgs, SilenceUsage: true, SilenceErrors: true, RunE: runPlatformLadderRuns}
	runCmd := &cobra.Command{
		Use: "run <id>", Short: "Show one platform ladder run and its tranches by ID", SilenceUsage: true, SilenceErrors: true, RunE: runPlatformLadderRun,
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return errors.New("platform-ladder run requires exactly one run UUID")
			}
			return validateAzureUUID(args[0], "ladder run ID")
		},
	}
	tranchesCmd := &cobra.Command{Use: "tranches", Short: "List platform ladder tranches for an account", Args: cobra.NoArgs, SilenceUsage: true, SilenceErrors: true, RunE: runPlatformLadderTranches}

	for _, c := range []*cobra.Command{configsCmd, runsCmd, runCmd, tranchesCmd} {
		c.Flags().String("format", "table", "Output format: table or json")
		group.AddCommand(c)
	}
	for _, c := range []*cobra.Command{runsCmd, tranchesCmd} {
		c.Flags().String("account-id", "", "Platform cloud account ID (required)")
		c.Flags().String("provider", "", "Cloud provider: aws, azure, or gcp (required)")
		c.Flags().String("after-created-at", "", "Pagination cursor timestamp (RFC3339)")
		c.Flags().String("after-id", "", "Pagination cursor UUID")
	}
	rootCmd.AddCommand(group)
}

type platformLadderConfig struct {
	MaxHourlyCommitPerRun      *float64 `json:"max_hourly_commit_per_run,omitempty"`
	ID                         string   `json:"id"`
	CloudAccountID             string   `json:"cloud_account_id"`
	Provider                   string   `json:"provider"`
	Mode                       string   `json:"mode"`
	Cadence                    string   `json:"cadence"`
	CreatedAt                  string   `json:"created_at"`
	UpdatedAt                  string   `json:"updated_at"`
	TargetCoverage             float64  `json:"target_coverage"`
	BufferFraction             float64  `json:"buffer_fraction"`
	BaselinePercentile         float64  `json:"baseline_percentile"`
	BufferUtilizationThreshold float64  `json:"buffer_utilization_threshold"`
	LookbackDays               int      `json:"lookback_days"`
	MaxActionsPerRun           int      `json:"max_actions_per_run"`
	Enabled                    bool     `json:"enabled"`
}

type platformLadderCursor struct {
	CreatedAt string `json:"created_at"`
	ID        string `json:"id"`
}

type platformLadderRun struct {
	BaselineUSDHr     *string `json:"baseline_usd_hr"`
	TargetUSDHr       *string `json:"target_usd_hr"`
	ExistingUSDHr     *string `json:"existing_usd_hr"`
	GapUSDHr          *string `json:"gap_usd_hr"`
	ID                string  `json:"id"`
	ConfigID          string  `json:"config_id"`
	Status            string  `json:"status"`
	TotalHourlyCommit string  `json:"total_hourly_commit"`
	StartedAt         string  `json:"started_at"`
	CreatedAt         string  `json:"created_at"`
	Actions           []any   `json:"actions"`
}

type platformLadderRunDetail struct {
	Tranches []platformLadderTranche `json:"tranches"`
	platformLadderRun
}

type platformLadderRunPage struct {
	NextCursor *platformLadderCursor `json:"next_cursor,omitempty"`
	Runs       []platformLadderRun   `json:"runs"`
	TotalCount int64                 `json:"total_count"`
}

type platformLadderTranche struct {
	ExecutionID   *string `json:"execution_id,omitempty"`
	ID            string  `json:"id"`
	RunID         string  `json:"run_id"`
	ConfigID      string  `json:"config_id"`
	Layer         string  `json:"layer_type"`
	Term          string  `json:"term"`
	Payment       string  `json:"payment_option"`
	Status        string  `json:"status"`
	RunStatus     string  `json:"run_status"`
	AmountUSDHr   string  `json:"amount_usd_hr"`
	ScheduledDate string  `json:"scheduled_date"`
	CreatedAt     string  `json:"created_at"`
	Revision      int64   `json:"revision"`
}

type platformLadderTimelinePage struct {
	NextCursor *platformLadderCursor   `json:"next_cursor,omitempty"`
	TotalUSDHr string                  `json:"total_usd_hr"`
	Events     []platformLadderTranche `json:"events"`
	TotalCount int64                   `json:"total_count"`
}

type platformLadderEnv struct {
	ctx    context.Context
	cancel context.CancelFunc
	origin *url.URL
	key    insurance.Secret
	format string
}

func runPlatformLadderConfigs(cmd *cobra.Command, _ []string) error {
	env, err := platformLadderSetup(cmd)
	defer env.cancel()
	if err != nil {
		return platformPlanResultError(env.ctx, err)
	}
	body, err := platformFetchBytes(env.ctx, env.origin, "/api/ladder/configs", nil, env.key, "platform ladder")
	if err != nil {
		return platformPlanResultError(env.ctx, err)
	}
	var page struct {
		Configs []platformLadderConfig `json:"configs"`
	}
	if err := decodePlatformJSON(body, &page); err != nil {
		return platformPlanResultError(env.ctx, err)
	}
	return platformLadderEmit(env.ctx, cmd.OutOrStdout(), page, renderConfigsTable(page.Configs), env.format, env.key)
}

func runPlatformLadderRuns(cmd *cobra.Command, _ []string) error {
	env, err := platformLadderSetup(cmd)
	defer env.cancel()
	if err != nil {
		return platformPlanResultError(env.ctx, err)
	}
	q, err := platformLadderQuery(cmd)
	if err != nil {
		return err
	}
	var combined platformLadderRunPage
	err = fetchPlatformLadderPages(env, "/api/ladder/runs", "runs", q, func(body []byte) (*platformLadderCursor, error) {
		var page platformLadderRunPage
		if decErr := decodePlatformJSON(body, &page); decErr != nil {
			return nil, decErr
		}
		combined.Runs = append(combined.Runs, page.Runs...)
		combined.TotalCount = page.TotalCount
		return page.NextCursor, nil
	})
	if err != nil {
		return platformPlanResultError(env.ctx, err)
	}
	return platformLadderEmit(env.ctx, cmd.OutOrStdout(), combined, renderRunsTable(combined), env.format, env.key)
}

func runPlatformLadderRun(cmd *cobra.Command, args []string) error {
	env, err := platformLadderSetup(cmd)
	defer env.cancel()
	if err != nil {
		return platformPlanResultError(env.ctx, err)
	}
	body, err := platformFetchBytes(env.ctx, env.origin, "/api/ladder/runs/"+args[0], nil, env.key, "platform ladder")
	if err != nil {
		return platformPlanResultError(env.ctx, err)
	}
	var detail platformLadderRunDetail
	if err := decodePlatformJSON(body, &detail); err != nil {
		return platformPlanResultError(env.ctx, err)
	}
	return platformLadderEmit(env.ctx, cmd.OutOrStdout(), detail, renderRunDetailTable(detail), env.format, env.key)
}

func runPlatformLadderTranches(cmd *cobra.Command, _ []string) error {
	env, err := platformLadderSetup(cmd)
	defer env.cancel()
	if err != nil {
		return platformPlanResultError(env.ctx, err)
	}
	q, err := platformLadderQuery(cmd)
	if err != nil {
		return err
	}
	var combined platformLadderTimelinePage
	err = fetchPlatformLadderPages(env, "/api/ladder/tranches", "tranches", q, func(body []byte) (*platformLadderCursor, error) {
		var page platformLadderTimelinePage
		if decErr := decodePlatformJSON(body, &page); decErr != nil {
			return nil, decErr
		}
		combined.Events = append(combined.Events, page.Events...)
		combined.TotalCount = page.TotalCount
		combined.TotalUSDHr = page.TotalUSDHr
		return page.NextCursor, nil
	})
	if err != nil {
		return platformPlanResultError(env.ctx, err)
	}
	return platformLadderEmit(env.ctx, cmd.OutOrStdout(), combined, renderTranchesTable(combined), env.format, env.key)
}

func fetchPlatformLadderPages(env platformLadderEnv, endpoint, kind string, q url.Values, onPage func([]byte) (*platformLadderCursor, error)) error {
	seen := map[platformLadderCursor]bool{}
	if q.Has("after_created_at") && q.Has("after_id") {
		seen[platformLadderCursor{CreatedAt: q.Get("after_created_at"), ID: q.Get("after_id")}] = true
	}
	for range platformLadderMaxPages {
		body, err := platformFetchBytes(env.ctx, env.origin, endpoint, q, env.key, "platform ladder")
		if err != nil {
			return err
		}
		next, err := onPage(body)
		if err != nil {
			return err
		}
		if next == nil {
			return nil
		}
		if err := validatePlatformLadderCursor(*next); err != nil {
			return fmt.Errorf("platform ladder %s %w", kind, err)
		}
		if seen[*next] {
			return fmt.Errorf("platform ladder %s cursor did not advance", kind)
		}
		seen[*next] = true
		q.Set("after_created_at", next.CreatedAt)
		q.Set("after_id", next.ID)
	}
	return fmt.Errorf("platform ladder %s exceeded %d pages", kind, platformLadderMaxPages)
}

func validatePlatformLadderCursor(c platformLadderCursor) error {
	stamp, err := time.Parse(time.RFC3339Nano, c.CreatedAt)
	if err != nil || stamp.IsZero() {
		return errors.New("returned invalid cursor timestamp")
	}
	if validateAzureUUID(c.ID, "next_cursor.id") != nil {
		return errors.New("returned invalid cursor ID")
	}
	return nil
}

func platformLadderSetup(cmd *cobra.Command) (platformLadderEnv, error) {
	ctx, cancel := context.WithTimeout(cmd.Root().Context(), 30*time.Second)
	env := platformLadderEnv{ctx: ctx, cancel: cancel}
	format, err := cmd.Flags().GetString("format")
	if err != nil {
		return env, err
	}
	if format != "table" && format != "json" {
		return env, errors.New("--format must be table or json")
	}
	origin, key, err := platformPlanSettings()
	if err != nil {
		return env, err
	}
	env.origin, env.key, env.format = origin, key, format
	return env, nil
}

func platformLadderQuery(cmd *cobra.Command) (url.Values, error) {
	accountID, err := cmd.Flags().GetString("account-id")
	if err != nil {
		return nil, err
	}
	if _, textErr := archeraQuoteText("account-id", accountID); textErr != nil {
		return nil, textErr
	}
	provider, err := cmd.Flags().GetString("provider")
	if err != nil {
		return nil, err
	}
	if provider != "aws" && provider != "azure" && provider != "gcp" {
		return nil, errors.New("--provider must be aws, azure, or gcp")
	}
	return addPlatformLadderCursor(cmd, url.Values{"account_id": {accountID}, "provider": {provider}})
}

func addPlatformLadderCursor(cmd *cobra.Command, q url.Values) (url.Values, error) {
	afterCreated, err := cmd.Flags().GetString("after-created-at")
	if err != nil {
		return nil, err
	}
	afterID, err := cmd.Flags().GetString("after-id")
	if err != nil {
		return nil, err
	}
	if (afterCreated == "") != (afterID == "") {
		return nil, errors.New("--after-created-at and --after-id must be supplied together")
	}
	if afterCreated != "" {
		stamp, err := time.Parse(time.RFC3339Nano, afterCreated)
		if err != nil || stamp.IsZero() {
			return nil, errors.New("--after-created-at must be a valid non-zero RFC3339 timestamp")
		}
		if err := validateAzureUUID(afterID, "after-id"); err != nil {
			return nil, err
		}
		q.Set("after_created_at", afterCreated)
		q.Set("after_id", afterID)
	}
	return q, nil
}

func decodePlatformJSON(body []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(dst); err != nil {
		return errors.New("platform ladder response is invalid")
	}
	var trailing any
	if dec.Decode(&trailing) != io.EOF {
		return errors.New("platform ladder response is invalid")
	}
	return nil
}

func platformLadderEmit(ctx context.Context, w io.Writer, value any, table []byte, format string, key insurance.Secret) error {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return errors.New("platform ladder result could not be rendered")
	}
	if platformPlanContainsKey(string(encoded), key) {
		return errors.New("platform ladder result withheld because it contains the configured credential")
	}
	output := encoded
	output = append(output, '\n')
	if format == "table" {
		if platformPlanContainsKey(string(table), key) {
			return errors.New("platform ladder result withheld because it contains the configured credential")
		}
		output = table
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return platformWriteChecked(w, output, "platform ladder")
}

func renderConfigsTable(configs []platformLadderConfig) []byte {
	var b bytes.Buffer
	_, _ = fmt.Fprintln(&b, "ID\tACCOUNT\tPROVIDER\tENABLED\tMODE\tCADENCE\tTARGET_PCT")
	for i := range configs {
		c := &configs[i]
		_, _ = fmt.Fprintf(&b, "%s\t%s\t%s\t%t\t%s\t%s\t%g\n",
			archeraSanitize(c.ID), archeraSanitize(c.CloudAccountID), archeraSanitize(c.Provider),
			c.Enabled, archeraSanitize(c.Mode), archeraSanitize(c.Cadence), c.TargetCoverage)
	}
	return b.Bytes()
}

func renderRunsTable(page platformLadderRunPage) []byte {
	var b bytes.Buffer
	_, _ = fmt.Fprintf(&b, "Total: %d\n", page.TotalCount)
	writeRunRows(&b, page.Runs)
	return b.Bytes()
}

func renderRunDetailTable(detail platformLadderRunDetail) []byte {
	var b bytes.Buffer
	writeRunRows(&b, []platformLadderRun{detail.platformLadderRun})
	_, _ = fmt.Fprintf(&b, "Tranches: %d\n", len(detail.Tranches))
	writeTrancheRows(&b, detail.Tranches)
	return b.Bytes()
}

func writeRunRows(b *bytes.Buffer, runs []platformLadderRun) {
	_, _ = fmt.Fprintln(b, "ID\tSTATUS\tCOMMIT_USD_HR\tTARGET\tEXISTING\tGAP\tCREATED_AT")
	for i := range runs {
		r := &runs[i]
		_, _ = fmt.Fprintf(b, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			archeraSanitize(r.ID), archeraSanitize(r.Status), archeraSanitize(r.TotalHourlyCommit),
			archeraStr(r.TargetUSDHr), archeraStr(r.ExistingUSDHr), archeraStr(r.GapUSDHr), archeraSanitize(r.CreatedAt))
	}
}

func renderTranchesTable(page platformLadderTimelinePage) []byte {
	var b bytes.Buffer
	_, _ = fmt.Fprintf(&b, "Total: %d   Total USD/hr: %s\n", page.TotalCount, archeraSanitize(page.TotalUSDHr))
	writeTrancheRows(&b, page.Events)
	return b.Bytes()
}

func writeTrancheRows(b *bytes.Buffer, events []platformLadderTranche) {
	_, _ = fmt.Fprintln(b, "ID\tRUN_ID\tLAYER\tTERM\tPAYMENT\tAMOUNT_USD_HR\tSTATUS\tSCHEDULED")
	for i := range events {
		e := &events[i]
		_, _ = fmt.Fprintf(b, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			archeraSanitize(e.ID), archeraSanitize(e.RunID), archeraSanitize(e.Layer), archeraSanitize(e.Term),
			archeraSanitize(e.Payment), archeraSanitize(e.AmountUSDHr), archeraSanitize(e.Status), archeraSanitize(e.ScheduledDate))
	}
}
