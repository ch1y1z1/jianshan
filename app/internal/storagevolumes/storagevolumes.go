package storagevolumes

import "context"

// Volume describes a mounted storage volume reported by Android's StorageManager.
type Volume struct {
	Path      string `json:"path"`
	Label     string `json:"label"`
	UUID      string `json:"uuid"`
	Primary   bool   `json:"primary"`
	Removable bool   `json:"removable"`
	ReadOnly  bool   `json:"readOnly"`
}

// List returns the currently mounted storage volumes on Android, or
// errors.ErrUnsupported on other platforms.
func List(ctx context.Context) ([]Volume, error) {
	return list(ctx)
}
