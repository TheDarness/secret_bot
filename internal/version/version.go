// Package version містить несекретні відомості про збірку: версію, commit і час.
// Значення підставляються під час складання образу через -ldflags -X; якщо їх не задано,
// commit береться з вбудованих відомостей збірки Go (vcs.revision), якщо вони є.
package version

import (
	"fmt"
	"runtime"
	"runtime/debug"
)

var (
	Version   = "dev"
	Commit    = "unknown"
	BuildTime = "unknown"
)

type Details struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildTime string `json:"build_time"`
	GoVersion string `json:"go_version"`
	Platform  string `json:"platform"`
}

func Info() Details {
	d := Details{Version: Version, Commit: Commit, BuildTime: BuildTime, GoVersion: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH}
	if d.Commit == "unknown" || d.Commit == "" {
		if bi, ok := debug.ReadBuildInfo(); ok {
			for _, s := range bi.Settings {
				if s.Key == "vcs.revision" && s.Value != "" {
					d.Commit = s.Value
				}
			}
		}
	}
	return d
}

// String — один рядок для `bot -version` і для журналу запуску.
func (d Details) String() string {
	return fmt.Sprintf("secretbot version=%s commit=%s built=%s go=%s platform=%s", d.Version, d.Commit, d.BuildTime, d.GoVersion, d.Platform)
}
