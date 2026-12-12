package client

import (
	"errors"
	"slices"
	"strings"

	"github.com/wencaiwulue/sship/pkg/ssh"
)

// androidServiceSource is the Kotlin file that holds the Android copy of the
// connection failure classification. A test compares the two lists.
const androidServiceSource = "../../android/app/src/main/java/dev/sship/app/SshipVpnService.kt"

// permanentConnectMarkers are message fragments of connection failures that
// do not heal by retrying: the server is not running, an address or a local
// file is wrong, the server's DNS is unusable. The list is the same as the
// one in the Android service; keep the two in step.
var permanentConnectMarkers = []string{
	"connect: connection refused",
	"ssh config invalid",
	"cannot resolve SSH key file path",
	"cannot read SSH key file",
	"cannot parse SSH key file",
	"parse PAC ",
	"invalid mode ",
	"remote DNS is loopback-only",
	"host key changed",
	"no such host",
	"missing port in address",
	"too many colons in address",
}

// transientOnReconnect lists failures that are permanent for a first
// connection but heal by themselves during a reconnect. A name that does not
// resolve is a wrong address on a first connection. During a reconnect the
// same address connected a moment ago, so a failed lookup only means that the
// network or its name service is still down, for example right after the
// computer woke from sleep.
var transientOnReconnect = []string{"no such host"}

// Authentication failures reported without the handshake wording.
var connectAuthMarkers = []string{"unable to authenticate", "authentication failed"}

// An SSH handshake failure that mentions one of these is an authentication
// failure as well.
var connectHandshakeAuthMarkers = []string{"password", "publickey"}

const connectHandshakeMarker = "ssh: handshake"

// isConnectAuthFailure reports a rejected password or key. It matches the
// same messages as the Android service.
func isConnectAuthFailure(message string) bool {
	message = strings.ToLower(message)
	for _, marker := range connectAuthMarkers {
		if strings.Contains(message, marker) {
			return true
		}
	}
	if !strings.Contains(message, connectHandshakeMarker) {
		return false
	}
	for _, marker := range connectHandshakeAuthMarkers {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

// retriableConnectFailure reports whether a failed reconnect attempt may
// succeed if it is tried again later. It is only consulted after an
// established session was interrupted, so the address and the credentials
// already worked once. Only a failure to reach the SSH server can heal by
// itself, and only when it is not one of the permanent failures: a rejected
// login, a server that is not running or a local configuration error. The
// failures in transientOnReconnect are retried here as well. Every other
// session error, such as a tunnel device that cannot be created or a failed
// server installation, is final.
func retriableConnectFailure(err error) bool {
	if err == nil || !errors.Is(err, ssh.ErrSSHConnect) {
		return false
	}
	message := strings.ToLower(err.Error())
	if isConnectAuthFailure(message) {
		return false
	}
	for _, marker := range permanentConnectMarkers {
		if slices.Contains(transientOnReconnect, marker) {
			continue
		}
		if strings.Contains(message, strings.ToLower(marker)) {
			return false
		}
	}
	return true
}
