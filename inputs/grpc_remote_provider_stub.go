//go:build no_ibex

package inputs

import (
	"fmt"

	"flashcat.cloud/categraf/config"
)

// gRPC control is part of the IBEX agent build. Keep no_ibex builds compiling
// and fail clearly if the feature is requested in a binary without IBEX.
func newGRPCProvider(_ *config.ConfigType, _ InputOperation) (*HTTPProvider, error) {
	return nil, fmt.Errorf("ibex gRPC provider is unavailable in a no_ibex build")
}
