package services

// WebsiteHostingError contains only operator-actionable setup information, never
// provider credentials, connection strings or tenant records.
type WebsiteHostingError struct{ Code, Message string }

func (e *WebsiteHostingError) Error() string       { return e.Message }
func (e *WebsiteHostingError) Unwrap() error       { return ErrDomainUnavailable }
func (e *WebsiteHostingError) HostingCode() string { return e.Code }
func websiteHostingFailure(code, message string) error {
	return &WebsiteHostingError{Code: code, Message: message}
}
