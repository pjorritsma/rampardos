package handlers

import (
	"errors"
	"net/http"

	custommw "github.com/lenisko/rampardos/internal/middleware"
	"github.com/lenisko/rampardos/internal/services/renderer"
)

// chargeRender books one unit of render budget against r's client when
// this request ran a generation itself (ran), whatever came of it: a
// render that failed or timed out still held a worker.
//
// The exception is a style that does not exist. The renderer finds that
// out from one stat, before any pool or worker is involved, so it is a
// rejected parameter like a bad zoom, and those are free.
func chargeRender(r *http.Request, ran bool, err error) {
	if !ran || errors.Is(err, renderer.ErrUnknownStyle) {
		return
	}
	custommw.ChargeRender(r)
}
