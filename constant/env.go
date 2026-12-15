package constant

import "regexp"

var StreamingTimeout int
var DifyDebug bool
var MaxFileDownloadMB int
var StreamScannerMaxBufferMB int
var ForceStreamOption bool
var CountToken bool
var GetMediaToken bool
var GetMediaTokenNotStream bool
var UpdateTask bool
var MaxRequestBodyMB int

// PluginMemoryLimitMB is the memory the JavaScript of one plugin hook call may
// keep, in MiB; 0 means no limit.
var PluginMemoryLimitMB = 512

var AnonymousRequestBodyLimitKB int
var AzureDefaultAPIVersion string
var NotifyLimitCount int
var NotificationLimitDurationMinute int
var GenerateDefaultToken bool
var ErrorLogEnabled bool
var RouteV22Enabled bool
var routeV22SimulationGroup string
var TaskQueryLimit int
var TaskTimeoutMinutes int
var TaskPollMaxFailures = 20
var TaskPluginProtocolTimeoutSeconds int
var TaskPluginProtocolTickMilliseconds int
var TaskPluginProtocolTickJitterMilliseconds int
var TaskPluginProtocolHeartbeatSeconds int

// temporary variable for sora patch, will be removed in future
var TaskPricePatches []string

// TrustedRedirectDomains is a list of trusted domains for redirect URL validation.
// Domains support subdomain matching (e.g., "example.com" matches "sub.example.com").
var TrustedRedirectDomains []string

// SetRouteV22SimulationGroup is called only at startup. A malformed value must
// never enable production diagnostics or match a list of groups.
func SetRouteV22SimulationGroup(value string) {
	routeV22SimulationGroup = ""
	if valid, _ := regexp.MatchString(`^JKY-SIM-[0-9]{4}-[A-Z]$`, value); valid {
		routeV22SimulationGroup = value
	}
}

func RouteV22SimulationGroup() string {
	return routeV22SimulationGroup
}

func RouteV22Active() bool {
	return RouteV22Enabled || routeV22SimulationGroup != ""
}
