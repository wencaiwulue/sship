package update

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// versionPattern accepts release tags (vX.Y.Z) and full versions with a
// YYYYMMDDHHmm build timestamp. Anything else, such as "latest" or "dev",
// is unknown.
var versionPattern = regexp.MustCompile(`^v?([0-9]+)\.([0-9]+)\.([0-9]+)(?:\+([0-9]{12}))?$`)

type Version struct {
	Major, Minor, Patch int
	Timestamp           string
	Raw                 string
}

// ParseVersion returns an error for values it cannot interpret; the caller
// must treat that version as unknown rather than compatible.
func ParseVersion(raw string) (Version, error) {
	m := versionPattern.FindStringSubmatch(raw)
	if m == nil {
		return Version{}, fmt.Errorf("invalid version %q", raw)
	}
	v := Version{Timestamp: m[4], Raw: raw}
	for index, destination := range []*int{&v.Major, &v.Minor, &v.Patch} {
		n, err := strconv.Atoi(m[index+1])
		if err != nil {
			return Version{}, err
		}
		*destination = n
	}
	return v, nil
}

// CompatibleWith compares only X.Y; the patch level and build timestamp do
// not affect protocol compatibility.
func (v Version) CompatibleWith(other Version) bool {
	return v.Major == other.Major && v.Minor == other.Minor
}

// Compare orders by X.Y.Z first and by build timestamp within the same
// X.Y.Z. A version without a timestamp sorts before any timestamped build
// of the same X.Y.Z.
func (v Version) Compare(other Version) int {
	for _, pair := range [][2]int{{v.Major, other.Major}, {v.Minor, other.Minor}, {v.Patch, other.Patch}} {
		if pair[0] < pair[1] {
			return -1
		}
		if pair[0] > pair[1] {
			return 1
		}
	}
	if v.Timestamp < other.Timestamp {
		return -1
	}
	if v.Timestamp > other.Timestamp {
		return 1
	}
	return 0
}

// ParseVersionOutput extracts the Version line printed by `sship version`.
func ParseVersionOutput(output string) (Version, error) {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Version:") {
			return ParseVersion(strings.TrimSpace(strings.TrimPrefix(line, "Version:")))
		}
	}
	return Version{}, fmt.Errorf("no Version line in command output")
}
