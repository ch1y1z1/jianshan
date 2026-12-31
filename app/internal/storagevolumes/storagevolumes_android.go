//go:build android

package storagevolumes

import (
	"context"

	"github.com/egoist/mygo"
)

func list(ctx context.Context) ([]Volume, error) {
	var resp struct {
		Volumes []Volume `json:"volumes"`
	}
	if err := mygo.Native("storagevolumes").Call(ctx, "list", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Volumes, nil
}
