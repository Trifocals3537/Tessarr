package parser

import (
	"errors"
	"fmt"

	"github.com/Trifocals3537/tessarr/internal/nntp"
)

// ErrNZBArticlesUnavailable identifies an NZB whose required probe articles
// are definitively absent from every configured provider. Callers may treat
// this as a release-specific rejection; connection, authentication, timeout,
// and parser failures deliberately remain distinguishable.
var ErrNZBArticlesUnavailable = errors.New("NZB articles unavailable")

var errFileTypeUndetected = errors.New("file type could not be detected")

type articleProbeFailures struct {
	count              int
	allArticlesMissing bool
	first              error
	kinds              uint16
}

func (f *articleProbeFailures) add(err error) {
	if err == nil {
		return
	}
	if f.count == 0 {
		f.allArticlesMissing = true
		f.first = err
	}
	f.count++
	f.kinds |= rejectionMask(err)
	// A corrupt copy can trigger provider failover without proving that
	// the release is absent from all providers.
	if nntp.ArticleUnavailableReasonOf(err) != nntp.ArticleAbsent {
		f.allArticlesMissing = false
	}
}

func (f *articleProbeFailures) merge(other articleProbeFailures) {
	if other.count == 0 {
		return
	}
	if f.count == 0 {
		*f = other
		return
	}
	f.count += other.count
	f.kinds |= other.kinds
	f.allArticlesMissing = f.allArticlesMissing && other.allArticlesMissing
}

func (f articleProbeFailures) rejectionError() error {
	if f.count == 0 {
		return nil
	}
	return &probeFailureError{kinds: f.kinds}
}

func (f articleProbeFailures) unavailableError() error {
	if f.count == 0 || !f.allArticlesMissing {
		return nil
	}
	return &ArticlesUnavailableError{count: f.count, cause: f.first}
}

// ArticlesUnavailableError represents parser-confirmed release unavailability,
// rather than an individual missing probe. Its original message and cause remain
// available to existing errors.Is/errors.As callers.
type ArticlesUnavailableError struct {
	count int
	cause error
}

func (e *ArticlesUnavailableError) Error() string {
	return fmt.Sprintf(
		"%v: %d required article probe(s) failed; first failure: %v",
		ErrNZBArticlesUnavailable,
		e.count,
		e.cause,
	)
}

func (e *ArticlesUnavailableError) Is(target error) bool {
	return target == ErrNZBArticlesUnavailable
}

func (e *ArticlesUnavailableError) Unwrap() error {
	return e.cause
}
