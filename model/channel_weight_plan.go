package model

import (
	"errors"
	"strconv"
	"strings"
)

var (
	ErrChannelWeightConflict  = errors.New("channel weights or preview changed")
	ErrChannelWeightInvalid   = errors.New("invalid channel weight edit")
	ErrChannelWeightRange     = errors.New("channel weight out of range")
	ErrChannelWeightForbidden = errors.New("channel weight editor requires a root session")
)

// Values are ordinary integer channel weights. The fixed-point denominator
// below is used only while parsing the operator's input, never for routing.
const (
	maxBatchChannelWeight       = 1_000_000
	weightInputUnit       int64 = 10_000
)

type ChannelWeightRequest struct {
	Revision        string               `json:"revision"`
	Operation       string               `json:"operation"`
	Value           string               `json:"value,omitempty"`
	IDs             []int                `json:"ids,omitempty"`
	Custom          []ChannelWeightInput `json:"custom,omitempty"`
	UndoOf          string               `json:"undo_of,omitempty"`
	IncludeZero     bool                 `json:"include_zero,omitempty"`
	IncludeDisabled bool                 `json:"include_disabled,omitempty"`
	PreviewToken    string               `json:"preview_token,omitempty"`
}

type ChannelWeightInput struct {
	ID     int `json:"id"`
	Weight int `json:"weight"`
}

type ChannelWeightChange struct {
	ID       int `json:"id"`
	Previous int `json:"previous"`
	Weight   int `json:"weight"`
}

type ChannelWeightResult struct {
	Revision     string                `json:"revision"`
	Changes      []ChannelWeightChange `json:"changes"`
	Skipped      []int                 `json:"skipped"`
	PreviewToken string                `json:"preview_token,omitempty"`
	EventID      string                `json:"event_id,omitempty"`
}

// Parse at most four decimal places. Bounding both operands keeps even
// 1,000,000 × 1,000,000 × 10,000 within int64. Never silently cap a product.
func weightOperand(operation, value string) (int64, error) {
	whole, frac, decimal := strings.Cut(value, ".")
	if whole == "" || len(whole) > 7 || len(frac) > 4 || (decimal && frac == "") {
		return 0, ErrChannelWeightInvalid
	}
	for _, digit := range whole + frac {
		if digit < '0' || digit > '9' {
			return 0, ErrChannelWeightInvalid
		}
	}
	n, err := strconv.ParseInt(whole+frac+strings.Repeat("0", 4-len(frac)), 10, 64)
	if err != nil || n <= 0 || n > maxBatchChannelWeight*weightInputUnit {
		return 0, ErrChannelWeightRange
	}
	switch operation {
	case "multiply", "divide", "increase_percent":
	case "decrease_percent":
		if n > 100*weightInputUnit {
			return 0, ErrChannelWeightRange
		}
	case "add", "subtract", "set", "cap", "floor":
		if decimal {
			return 0, ErrChannelWeightInvalid
		}
	default:
		return 0, ErrChannelWeightInvalid
	}
	return n, nil
}

func calculateChannelWeight(before int, operation string, operand int64) (int, error) {
	if before < 0 || before > maxBatchChannelWeight {
		return 0, ErrChannelWeightRange
	}
	current := int64(before)
	numerator, denominator := current, int64(1)
	switch operation {
	case "multiply":
		numerator, denominator = current*operand, weightInputUnit
	case "divide":
		numerator, denominator = current*weightInputUnit, operand
	case "increase_percent":
		numerator, denominator = current*(100*weightInputUnit+operand), 100*weightInputUnit
	case "decrease_percent":
		numerator, denominator = current*(100*weightInputUnit-operand), 100*weightInputUnit
	case "add":
		numerator += operand / weightInputUnit
	case "subtract":
		numerator -= operand / weightInputUnit
	case "set":
		numerator = operand / weightInputUnit
	case "cap":
		numerator = min(current, operand/weightInputUnit)
	case "floor":
		numerator = max(current, operand/weightInputUnit)
	default:
		return 0, ErrChannelWeightInvalid
	}
	// Half up, with a lower bound of one for existing positive weights.
	result := max(min(current, 1), (numerator+denominator/2)/denominator)
	if result > maxBatchChannelWeight {
		return 0, ErrChannelWeightRange
	}
	return int(result), nil
}

func planChannelWeights(snapshot ChannelWeightSnapshot, req ChannelWeightRequest) (ChannelWeightResult, error) {
	result := ChannelWeightResult{Revision: snapshot.Revision, Changes: []ChannelWeightChange{}, Skipped: []int{}}
	if req.Revision == "" || req.Revision != snapshot.Revision {
		return result, ErrChannelWeightConflict
	}
	if req.Operation == "undo" {
		if req.UndoOf == "" || req.Value != "" || len(req.IDs)+len(req.Custom) != 0 || req.IncludeDisabled || req.IncludeZero {
			return result, ErrChannelWeightInvalid
		}
		if len(snapshot.History) == 0 {
			return result, ErrChannelWeightConflict
		}
		last := snapshot.History[0]
		if last.EventID != req.UndoOf || last.UndoOf != "" || len(last.Changes) == 0 ||
			last.after != affectedChannelRevision(snapshot.Items, last.Changes) {
			return result, ErrChannelWeightConflict
		}
		for _, change := range last.Changes {
			result.Changes = append(result.Changes, ChannelWeightChange{ID: change.ID, Previous: change.Weight, Weight: change.Previous})
		}
		return result, nil
	}

	if req.UndoOf != "" {
		return result, ErrChannelWeightInvalid
	}
	targets := make(map[int]int)
	var operand int64
	if req.Operation == "custom" {
		if len(req.IDs) != 0 || req.Value != "" {
			return result, ErrChannelWeightInvalid
		}
		for _, edit := range req.Custom {
			if edit.ID <= 0 || targets[edit.ID] != 0 {
				return result, ErrChannelWeightInvalid
			}
			if edit.Weight < 1 || edit.Weight > maxBatchChannelWeight {
				return result, ErrChannelWeightRange
			}
			targets[edit.ID] = edit.Weight
		}
	} else {
		if len(req.Custom) != 0 {
			return result, ErrChannelWeightInvalid
		}
		var err error
		operand, err = weightOperand(req.Operation, req.Value)
		if err != nil {
			return result, err
		}
		for _, id := range req.IDs {
			if _, exists := targets[id]; id <= 0 || exists {
				return result, ErrChannelWeightInvalid
			}
			targets[id] = 0
		}
	}
	if len(targets) == 0 {
		return result, ErrChannelWeightInvalid
	}
	// Use the database order for a reproducible preview and audit record.
	for _, item := range snapshot.Items {
		target, selected := targets[item.ID]
		if !selected {
			continue
		}
		delete(targets, item.ID)
		if item.Protected || (!item.Routable && !req.IncludeDisabled) || (item.Weight == 0 && !req.IncludeZero) {
			result.Skipped = append(result.Skipped, item.ID)
			continue
		}
		if item.Weight < 0 || item.Weight > maxBatchChannelWeight {
			return result, ErrChannelWeightRange
		}
		if req.Operation != "custom" {
			var err error
			target, err = calculateChannelWeight(item.Weight, req.Operation, operand)
			if err != nil {
				return result, err
			}
		}
		if target != item.Weight {
			result.Changes = append(result.Changes, ChannelWeightChange{ID: item.ID, Previous: item.Weight, Weight: target})
		}
	}
	if len(targets) != 0 {
		return result, ErrChannelWeightConflict
	}
	return result, nil
}

// Hash only the affected post-edit rows. Newly added, unrelated channels
// should not prevent an undo. Both slices are in ascending ID order.
func affectedChannelRevision(items []ChannelWeightItem, changes []ChannelWeightChange) string {
	affected := make([]ChannelWeightItem, 0, len(changes))
	for _, item := range items {
		if len(affected) < len(changes) && item.ID == changes[len(affected)].ID {
			affected = append(affected, item)
		}
	}
	if len(affected) != len(changes) {
		return ""
	}
	return channelWeightDigest(affected)
}
