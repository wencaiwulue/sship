package client

import (
	"errors"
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

// retriableConnectFailure reports whether a failed attempt to open a session
// may succeed if it is tried again later. Only a failure to reach the SSH
// server can heal by itself, and only when it is not one of the permanent
// failures: a rejected login, a server that is not running, a wrong address
// or a local configuration error. Every other session error, such as a tunnel
// device that cannot be created or a failed server installation, is final.
func retriableConnectFailure(err error) bool {
	if err == nil || !errors.Is(err, ssh.ErrSSHConnect) {
		return false
	}
	message := err.Error()
	if isConnectAuthFailure(message) {
		return false
	}
	for _, marker := range permanentConnectMarkers {
		if strings.Contains(strings.ToLower(message), strings.ToLower(marker)) {
			return false
		}
	}
	return true
}
