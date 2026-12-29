package router

import (
	"net/url"
	"slices"
	"strings"
)

// builderURLHeader is where newer beacon nodes send a block once it's published. Prysm accepts it as gRPC metadata too.
//
// It mustn't be proxied, as it could be the URL of anything that the beacon node can reach, or of a server which
// logs the beacon node's IP address.
const builderURLHeader = "Eth-Builder-Url"

// removeFeeRecipient drops the fee recipient from a query string.
//
// Lodestar's validator client sends one when it asks for a block. Its beacon node would use that instead of the one
// from prepare_beacon_proposer, which is the only one we check.
//
// This includes strict_fee_recipient_check, which only applies to the fee recipient in the query.
func removeFeeRecipient(query string) string {
	return removeParam(query, "fee_recipient")
}

// removeParam drops a parameter from a query string, and leaves the rest of it as it was.
//
// Names can be written in several ways, such as "[fee_recipient]", so this drops anything similar.
func removeParam(query, name string) string {
	params := slices.DeleteFunc(strings.Split(query, "&"), func(param string) bool {
		decoded, err := url.QueryUnescape(param)
		return err != nil || strings.Contains(strings.ToLower(decoded), name)
	})
	return strings.Join(params, "&")
}
