package main

import (
	"strconv"
	"strings"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/LeanerCloud/cloud-commitments-go/providers/aws/services/memorydb"
	"github.com/LeanerCloud/cloud-commitments-go/providers/aws/services/savingsplans"
)

// csvDetailColumns are the report columns that carry the fields of a
// recommendation's polymorphic Details that Engine/Deployment cannot: Savings
// Plan identity and EC2 tenancy, scope and Availability Zone. They are
// appended after the original columns so existing readers, which look columns
// up by name, keep working. The writer and csvDetails below must stay in step.
// AvailabilityZone is set only for zonal EC2 rows: the library buys a zonal RI
// in that AZ and refuses one without it (#2174).
var csvDetailColumns = []string{"PlanType", "HourlyCommitment", "InstanceFamily", "OfferingID", "DetailsRegion", "Tenancy", "Scope", "AvailabilityZone"}

// detailCells renders rec.Details for csvDetailColumns, in that order.
func detailCells(rec common.Recommendation) []string {
	cells := make([]string, len(csvDetailColumns))
	switch d := rec.Details.(type) {
	case *common.SavingsPlanDetails:
		if d != nil {
			cells[0] = d.PlanType
			cells[1] = strconv.FormatFloat(d.HourlyCommitment, 'f', -1, 64)
			cells[2] = d.InstanceFamily
			cells[3] = d.OfferingID
			cells[4] = d.Region
		}
	case *common.ComputeDetails:
		if d != nil {
			cells[5], cells[6], cells[7] = d.Tenancy, d.Scope, d.AvailabilityZone
		}
	case common.ComputeDetails:
		cells[5], cells[6], cells[7] = d.Tenancy, d.Scope, d.AvailabilityZone
	}
	return cells
}

// csvDetails reconstructs the service Details of a CSV row. The purchase path
// needs them: RDS findOfferingID rejects nil Details, Savings Plan purchases
// need the plan type and hourly commitment, and EC2 offerings are keyed by
// platform, tenancy and scope. This mirrors the writer (extractEngine,
// extractDeployment, detailCells), so a CSV the tool wrote round-trips.
//
// A row without the identifying columns (a minimal or older CSV) keeps nil
// Details; validatePurchasePreconditions then reports it rather than the
// loader inventing values.
func csvDetails(rec common.Recommendation, record []string, colIdx map[string]int) (common.ServiceDetails, error) {
	if _, isSP := savingsplans.PlanTypeForServiceType(rec.Service); isSP {
		return csvSavingsPlanDetails(record, colIdx)
	}
	if rec.Service == common.ServiceMemoryDB {
		// MemoryDB reservations are engine-agnostic for purchase and the
		// inventory reports every node as ReservedNodeEngine, so the CSV engine
		// (blank, valkey, ...) must not reach the dedupe key or a replay re-buys.
		return &common.CacheDetails{Engine: memorydb.ReservedNodeEngine, NodeType: rec.ResourceType}, nil
	}
	engine := getCSVField(record, colIdx, "Engine")
	if engine == "" {
		return nil, nil
	}
	switch rec.Service {
	case common.ServiceRDS, common.ServiceRelationalDB:
		return &common.DatabaseDetails{
			Engine:        engine,
			AZConfig:      getCSVField(record, colIdx, "Deployment"),
			InstanceClass: rec.ResourceType,
		}, nil
	case common.ServiceElastiCache, common.ServiceCache:
		return &common.CacheDetails{Engine: engine, NodeType: rec.ResourceType}, nil
	case common.ServiceEC2, common.ServiceCompute:
		return &common.ComputeDetails{
			InstanceType: rec.ResourceType,
			Platform:     engine,
			Tenancy:      getCSVField(record, colIdx, "Tenancy"),
			Scope:        getCSVField(record, colIdx, "Scope"),
			// Blank for regional rows and for CSVs written before the column
			// existed; validatePurchasePreconditions refuses a zonal row
			// without it, as the library does.
			AvailabilityZone: getCSVField(record, colIdx, "AvailabilityZone"),
		}, nil
	}
	return nil, nil
}

func csvSavingsPlanDetails(record []string, colIdx map[string]int) (common.ServiceDetails, error) {
	planType := getCSVField(record, colIdx, "PlanType")
	if planType == "" && getCSVField(record, colIdx, "HourlyCommitment") == "" {
		return nil, nil
	}
	d := &common.SavingsPlanDetails{
		PlanType:       planType,
		InstanceFamily: getCSVField(record, colIdx, "InstanceFamily"),
		OfferingID:     getCSVField(record, colIdx, "OfferingID"),
		Region:         getCSVField(record, colIdx, "DetailsRegion"),
	}
	if err := parseCSVFloat(record, colIdx, "HourlyCommitment", &d.HourlyCommitment); err != nil {
		return nil, err
	}
	return d, nil
}

// stampSavingsPlanIdentity derives the duplicate-check identity of a Savings
// Plan row from what the purchase will actually buy, as the library's
// recommendation parser does for a live one: ResourceType is the canonical plan
// type of the row's service, plus ":<family>" for an EC2 Instance plan, and
// Region is Details.Region for EC2 Instance plans and empty otherwise. It
// overwrites whatever the file's ResourceType and Region columns say, so a
// hand-written row or one from an older release is matched against held plans
// the same way a fresh one is.
func stampSavingsPlanIdentity(rec *common.Recommendation) {
	d, ok := rec.Details.(*common.SavingsPlanDetails)
	if !ok || d == nil {
		return
	}
	planType, known := savingsplans.PlanTypeForServiceType(rec.Service)
	if !known {
		return
	}
	rec.ResourceType = string(planType)
	rec.Region = ""
	if rec.Service == common.ServiceSavingsPlansEC2Instance {
		rec.Region = d.Region
		if family := strings.TrimSpace(d.InstanceFamily); family != "" {
			rec.ResourceType += ":" + family
		}
	}
}
