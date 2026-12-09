//go:build !windows

package clipboard

import "context"

func ReadVirtualFiles(_ context.Context) ([]File, error) {
	return nil, nil
}
