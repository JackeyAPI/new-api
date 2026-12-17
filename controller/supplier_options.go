package controller

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/helper"
	"golang.org/x/net/http/httpguts"
)

// Explicit inputs shared by both channel editors. Never bind a model.Channel
// from supplier JSON; in particular setting must be merged field by field.
type supplierOptions struct {
	HeaderOverride     *string `json:"header_override"`
	ParamOverride      *string `json:"param_override"`
	StatusCodeMapping  *string `json:"status_code_mapping"`
	OpenAIOrganization *string `json:"openai_organization"`
	AutoBan            *int    `json:"auto_ban"`
	Setting            *string `json:"setting"`
	Proxy              *string `json:"proxy"`
}

const maxSupplierOverrideBytes = 32 << 10

func supplierHeaderAllowed(name string, v any) bool {
	s, ok := v.(string)
	if !ok || !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(s) ||
		strings.Contains(strings.ToLower(s), "{client_header:") {
		return false
	}
	name = strings.ToLower(name)
	switch name {
	case "*", "host", "connection", "transfer-encoding", "content-length", "accept-encoding", "content-encoding", "upgrade", "te", "trailer", "keep-alive", "cookie", "set-cookie", "expect", "forwarded", "x-real-ip", "x-original-url", "x-rewrite-url":
		return false
	}
	return !strings.HasPrefix(name, "x-forwarded-") && !strings.HasPrefix(name, "proxy-") && !strings.HasPrefix(name, "sec-websocket-")
}

func supplierErrorMapping(from string, value any) bool {
	for _, s := range []string{from, fmt.Sprint(value)} {
		n, err := strconv.Atoi(s)
		if err != nil || n < 400 || n > 599 || strconv.Itoa(n) != s {
			return false
		}
	}
	return true
}

// Only generation options may be changed. Do not expose the relay's request
// header/context operations, arbitrary JSON paths, routing or user content.
func supplierParamName(value any) bool {
	switch value {
	case "max_tokens", "max_completion_tokens", "max_output_tokens", "temperature", "top_p", "top_k", "min_p", "frequency_penalty", "presence_penalty", "repetition_penalty", "seed", "stop", "reasoning_effort", "reasoning.effort", "reasoning.summary", "verbosity", "text.verbosity", "parallel_tool_calls", "logprobs", "top_logprobs", "thinking.type", "thinking.budget_tokens":
		return true
	}
	return false
}

func supplierTokenLimit(field any) bool {
	switch field {
	case "max_tokens", "max_completion_tokens", "max_output_tokens", "thinking.budget_tokens":
		return true
	}
	return false
}

// A channel template runs after request validation. Apply the same ceiling to
// constants and only allow conversions between already bounded limit fields.
func supplierParamValue(field, value any) bool {
	if !supplierTokenLimit(field) {
		return true
	}
	number, ok := value.(float64)
	if !ok {
		return false
	}
	n, err := strconv.ParseUint(strconv.FormatFloat(number, 'f', -1, 64), 10, 32)
	if err != nil {
		return false
	}
	return !helper.ExceedsMaxTokensLimit(new(uint(n)))
}

func supplierParamAllowed(name string, value any) bool {
	if name != "operations" {
		return supplierParamName(name) && supplierParamValue(name, value)
	}
	ops, ok := value.([]any)
	if !ok || len(ops) > 64 {
		return false
	}
	for _, v := range ops {
		op, ok := v.(map[string]any)
		if !ok {
			return false
		}
		switch op["mode"] {
		case "set", "delete":
			if !supplierParamName(op["path"]) || (op["mode"] == "set" && !supplierParamValue(op["path"], op["value"])) {
				return false
			}
		case "move", "copy":
			if !supplierParamName(op["from"]) || !supplierParamName(op["to"]) || (supplierTokenLimit(op["to"]) && !supplierTokenLimit(op["from"])) {
				return false
			}
		default:
			return false
		}
		if cond, exists := op["conditions"]; exists {
			conditions, ok := cond.([]any)
			if !ok || len(conditions) > 16 {
				return false
			}
			for _, condition := range conditions {
				c, ok := condition.(map[string]any)
				if !ok || !(supplierParamName(c["path"]) || c["path"] == "model" || c["path"] == "request_path" || c["path"] == "stream") {
					return false
				}
			}
		}
	}
	return true
}

func cleanSupplierOption(raw *string, limit int, valid func(string, any) bool) (*string, error) {
	s := strings.TrimSpace(*raw)
	if s == "" {
		return nil, nil
	}
	var m map[string]any
	if len(s) > limit || common.UnmarshalJsonStr(s, &m) != nil || m == nil || len(m) > 128 {
		return nil, common.NewMessage("Invalid parameters")
	}
	if len(m) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	for k, v := range m {
		name := strings.ToLower(k)
		if seen[name] || !valid(k, v) {
			return nil, common.NewMessage("Invalid parameters")
		}
		seen[name] = true
	}
	return &s, nil
}

func (o supplierOptions) applyOptions(ch *model.Channel) error {
	if o == (supplierOptions{}) {
		return nil
	}
	for _, item := range []struct {
		field  string
		input  *string
		target **string
		valid  func(string, any) bool
		limit  int
	}{
		{supplierHeaderProof, o.HeaderOverride, &ch.HeaderOverride, supplierHeaderAllowed, maxSupplierOverrideBytes},
		{supplierParamProof, o.ParamOverride, &ch.ParamOverride, supplierParamAllowed, maxSupplierOverrideBytes},
		{"", o.StatusCodeMapping, &ch.StatusCodeMapping, supplierErrorMapping, 1024},
	} {
		if item.input == nil {
			continue
		}
		// Even re-submitting a platform value verbatim must not mint a supplier proof.
		if item.field != "" && nonemptyOverride(*item.target) && !supplierProvided(ch, item.field, *item.target) {
			return common.NewMessage("Remove platform overrides before changing upstream")
		}
		clean, err := cleanSupplierOption(item.input, item.limit, item.valid)
		if err != nil {
			return err
		}
		*item.target = clean
		if item.field != "" {
			markSupplierValue(ch, item.field, clean)
		}
	}
	if o.OpenAIOrganization != nil {
		if ch.OpenAIOrganization != nil && *ch.OpenAIOrganization != "" && !supplierProvided(ch, supplierOrgProof, ch.OpenAIOrganization) {
			return common.NewMessage("Remove platform overrides before changing upstream")
		}
		s := strings.TrimSpace(*o.OpenAIOrganization)
		if len(s) > 255 || !httpguts.ValidHeaderFieldValue(*o.OpenAIOrganization) {
			return common.NewMessage("Invalid parameters")
		}
		ch.OpenAIOrganization = &s
		markSupplierValue(ch, supplierOrgProof, &s)
	}
	if o.AutoBan != nil {
		if *o.AutoBan != 0 && *o.AutoBan != 1 {
			return common.NewMessage("Invalid parameters")
		}
		ch.AutoBan = o.AutoBan
	}
	if o.Setting != nil || o.Proxy != nil {
		return applySupplierBindings(ch, o.Setting, o.Proxy)
	}
	return nil
}
