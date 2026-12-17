package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	sdk "github.com/apteva/app-sdk"
)

// The overview is read by both the authenticated dashboard proxy and authorized
// contribution consumers. Render only the typed projection from the producer.
func readAutomationSummary(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, sdk.AppExportMaxBytes+1))
	if err != nil {
		return nil, err
	}
	value, err := sdk.ParseAppExport(data, sdk.SummaryExportContract)
	if err != nil {
		return nil, err
	}
	summary := value.(*sdk.SummaryExport)
	if summary.Automation == nil {
		return nil, errors.New("missing automation overview")
	}
	out, err := json.Marshal(summary)
	if err != nil || len(out) > sdk.AppExportMaxBytes {
		return nil, errors.New("invalid automation overview")
	}
	return out, nil
}

func validateAutomationResponse(resp *http.Response) error {
	if resp.StatusCode != http.StatusOK {
		return nil // Preserve upstream authorization and availability errors.
	}
	data, err := readAutomationSummary(resp.Body)
	if err != nil {
		return errors.New("invalid automation overview")
	}
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(data))
	resp.ContentLength = int64(len(data))
	resp.Header.Set("Content-Length", strconv.Itoa(len(data)))
	resp.Header.Set("Content-Type", "application/json")
	resp.Header.Set("Cache-Control", "no-store")
	resp.Header.Del("ETag")
	return nil
}
