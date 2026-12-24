package endpoints

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/julienschmidt/httprouter"
	"github.com/prebid/prebid-cache/backends"
	"github.com/prebid/prebid-cache/metrics"
	"github.com/prebid/prebid-cache/utils"
	log "github.com/sirupsen/logrus"
)

// GetHandler serves "GET /cache" requests.
type GetHandler struct {
	backend backends.Backend
	metrics *metrics.Metrics
	cfg     getHandlerConfig
}

type getHandlerConfig struct {
	allowCustomKeys bool
	refererLogRate  float64
}

// NewGetHandler returns the handle function for the "/cache" endpoint when it receives a GET request
func NewGetHandler(storage backends.Backend, metrics *metrics.Metrics, allowCustomKeys bool, refererSamplingRate float64) func(w http.ResponseWriter, r *http.Request, ps httprouter.Params) {
	getHandler := &GetHandler{
		// Assign storage client to get endpoint
		backend: storage,
		// pass metrics engine
		metrics: metrics,
		// Pass configuration values
		cfg: getHandlerConfig{
			allowCustomKeys: allowCustomKeys,
			refererLogRate:  refererSamplingRate,
		},
	}

	// Return handle function
	return getHandler.handle
}

func (e *GetHandler) handle(w http.ResponseWriter, r *http.Request, ps httprouter.Params) {
	e.metrics.RecordGetTotal()

	// If incoming request comes with a referer header, there's a e.cfg.refererLogRate percent chance
	// getting it logged
	if referer := r.Referer(); referer != "" && utils.RandomPick(e.cfg.refererLogRate) {
		log.Info("GET request Referer header: " + referer)
	}

	start := time.Now()

	uuid, parseErr := parseUUID(r, e.cfg.allowCustomKeys)
	if parseErr != nil {
		// parseUUID either returns http.StatusBadRequest or http.StatusNotFound. Both should be
		// accounted using RecordGetBadRequest()
		e.handleException(w, uuid, parseErr)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	storedData, err := e.backend.Get(ctx, uuid)
	if err != nil {
		e.handleException(w, uuid, err)
		return
	}

	if err := writeGetResponse(w, storedData); err != nil {
		e.handleException(w, uuid, err)
		return
	}

	// successfully retrieved value under uuid from the backend storage
	e.metrics.RecordGetDuration(time.Since(start))
	return
}

// parseUUID extracts the uuid value from the query and validates its
// lenght in case custom keys are not allowed.
func parseUUID(r *http.Request, allowCustomKeys bool) (string, error) {
	uuid := r.URL.Query().Get("uuid")
	if uuid == "" {
		return "", utils.NewPBCError(utils.MISSING_KEY)
	}
	// UUIDs are 36 characters long... so this quick check lets us filter out most invalid
	// ones before even checking the backend.
	if len(uuid) != 36 && (!allowCustomKeys) {
		return uuid, utils.NewPBCError(utils.KEY_LENGTH)
	}
	return uuid, nil
}

// writeGetResponse writes the "Content-Type" and "Content-Length" headers and sends back the stored data
// as a response if the stored data is prefixed by either the "xml" or "json"
func writeGetResponse(w http.ResponseWriter, storedData string) error {
	var body string
	if strings.HasPrefix(storedData, utils.XML_PREFIX) {
		w.Header().Set("Content-Type", "application/xml")
		body = storedData[len(utils.XML_PREFIX):]
	} else if strings.HasPrefix(storedData, utils.JSON_PREFIX) {
		w.Header().Set("Content-Type", "application/json")
		body = storedData[len(utils.JSON_PREFIX):]
	} else {
		return utils.NewPBCError(utils.UNKNOWN_STORED_DATA_TYPE)
	}

	// Without this header, net/http sends larger bodies chunked, and some CDNs only compress responses
	// that have a Content-Length.
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Write([]byte(body))
	return nil
}

// handleException logs the error message, updates the error metrics based on error type and replies
// back with the error message and an HTTP error code
func (e *GetHandler) handleException(w http.ResponseWriter, uuid string, err error) {
	if err != nil {
		// Prefix error message with "GET /cache " or "GET /cache uuid=..."
		errMsgBuilder := strings.Builder{}
		errMsgBuilder.WriteString("GET /cache")
		if len(uuid) > 0 {
			errMsgBuilder.WriteString(fmt.Sprintf(" uuid=%s", uuid))
		}
		errMsgBuilder.WriteString(fmt.Sprintf(": %s", err.Error()))
		errMsg := errMsgBuilder.String()

		// Determine the response status code based on error type
		errCode := http.StatusInternalServerError
		isKeyNotFound := false
		if pbcErr, isPBCErr := err.(utils.PBCError); isPBCErr {
			errCode = pbcErr.StatusCode
			isKeyNotFound = pbcErr.Type == utils.KEY_NOT_FOUND
		}

		// Log error metrics based on error type
		switch {
		case errCode >= http.StatusInternalServerError: // 500
			e.metrics.RecordGetError()
		case errCode >= http.StatusBadRequest: // 400
			e.metrics.RecordGetBadRequest()
		}

		// Determine log level
		if isKeyNotFound {
			log.Debug(errMsg)
		} else {
			log.Error(errMsg)
		}

		// Write error response
		http.Error(w, errMsg, errCode)
	}
}
