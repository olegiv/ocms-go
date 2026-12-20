// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package snippets

import (
	"errors"
	"fmt"
	"testing"

	"github.com/olegiv/ocms-go/internal/i18n"
)

func TestFieldsRecognizesWrappedErrors(t *testing.T) {
	if err := i18n.Init(nil); err != nil {
		t.Fatal(err)
	}
	if err := i18n.LoadTranslationsFromFS(locales, ""); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "ru"} {
		for _, cause := range []error{ErrTooLarge, errFragment, errStylesheetOrigins} {
			want := fieldError(lang, cause)
			invalid := &fieldErrors{head: cause, footer: fmt.Errorf("footer: %w", cause)}
			fields := Values{}.Fields(lang, true, nil, fmt.Errorf("save: %w", invalid))
			if want == "" || fields.HeadError != want || fields.FooterError != want {
				t.Errorf("%s, %v: got %q and %q, want %q", lang, cause, fields.HeadError, fields.FooterError, want)
			}
		}
		for _, err := range []error{nil, errors.New("unrelated")} {
			if got := fieldError(lang, err); got != "" {
				t.Errorf("%s, %v: unexpected field message %q", lang, err, got)
			}
		}
	}
}
