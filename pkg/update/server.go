package update

import (
	"context"
	"fmt"
	"strings"
	"time"

	gossh "golang.org/x/crypto/ssh"
)

// Compatibility is the classification of a client version against a server
// version. The zero value is Unknown, so a status or Info that has not been
// classified never reads as compatible.
type Compatibility int

const (
	Unknown Compatibility = iota
	Compatible
	Incompatible
)

func (c Compatibility) String() string {
	switch c {
	case Compatible:
		return "compatible"
	case Incompatible:
		return "incompatible"
	default:
		return "unknown"
	}
}

// ServerStatus is the outcome of a server version check. Compatibility and
// ServerVersion stay at their zero values unless both the client and the
// server reported a formal version.
type ServerStatus struct {
	ClientVersion, ServerVersion string
	Compatibility                Compatibility
}

// serverVersionCommand only prints the server's version; it changes nothing
// on the remote host. The installer puts the server in ~/.local/bin.
const serverVersionCommand = `if [ -x "$HOME/.local/bin/sship" ]; then "$HOME/.local/bin/sship" version; elif command -v sship >/dev/null 2>&1; then sship version; else exit 127; fi`

// remoteVersionProbe runs "sship version" on the server. The caller's
// deadline bounds the wait; an earlier caller deadline still applies. The
// output is never logged by this package so credentials stay out of logs.
var remoteVersionProbe = func(ctx context.Context, client *gossh.Client) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	session, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer session.Close()
	output := new(strings.Builder)
	session.Stdout = output
	// Closing the session is what makes Run return when the server never
	// answers; the deferred Close alone would only run after Run returns.
	stopClose := context.AfterFunc(ctx, func() { _ = session.Close() })
	defer stopClose()
	if err := session.Run(serverVersionCommand); err != nil {
		return "", err
	}
	return output.String(), nil
}

// CheckServerVersion queries the server version over the existing SSH
// connection and classifies it against the full client version. A client
// without a formal version is rejected before the server is contacted. A
// failed query or an unparsable version returns Unknown and a non-nil error;
// the caller decides whether that is fatal. It makes no download or install.
func CheckServerVersion(ctx context.Context, client *gossh.Client, clientVersion string) (ServerStatus, error) {
	status := ServerStatus{ClientVersion: clientVersion}
	parsedClient, err := ParseVersion(clientVersion)
	if err != nil {
		return status, err
	}
	output, err := remoteVersionProbe(ctx, client)
	if err != nil {
		return status, err
	}
	server, err := ParseVersionOutput(output)
	if err != nil {
		return status, err
	}
	status.ServerVersion = server.Raw
	status.Compatibility = Incompatible
	if parsedClient.CompatibleWith(server) {
		status.Compatibility = Compatible
	}
	return status, nil
}

// MajorMinor returns "X.Y" for a formal version and "" for anything else.
func MajorMinor(raw string) string {
	v, err := ParseVersion(raw)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d.%d", v.Major, v.Minor)
}
