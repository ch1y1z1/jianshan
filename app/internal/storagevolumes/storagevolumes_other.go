//go:build !android

package storagevolumes

import (
	"context"
	"errors"
)

func list(_ context.Context) ([]Volume, error) {
	return nil, errors.ErrUnsupported
}
