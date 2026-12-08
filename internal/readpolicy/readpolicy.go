// Package readpolicy classifies upstream operations for batch reads.
// Operation classification lives in classification.go; this file holds
// the presentation labels for the finite decision reason codes.
package readpolicy

// Label is presentation only; clients and runtime use finite reason codes.
func Label(reason string) string {
	switch reason {
	case "server_disabled":
		return "Connector disabled"
	case "tool_disabled":
		return "Tool disabled"
	case "catalog_unavailable":
		return "Check the connection to verify the catalog"
	default:
		return "No reviewed batch read rule"
	}
}
