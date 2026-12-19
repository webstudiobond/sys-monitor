package config

type fileReboot struct {
	Enabled *bool `json:"enabled"`
}

func buildReboot(raw *fileReboot) RebootConfig {
	if raw == nil {
		return RebootConfig{Enabled: true}
	}
	return RebootConfig{Enabled: raw.Enabled == nil || *raw.Enabled}
}
