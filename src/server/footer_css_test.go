package server

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFooterLinksUseMinimumTouchTarget(t *testing.T) {
	commonCSS, err := staticFS.ReadFile("static/css/common.css")
	require.NoError(t, err)
	componentsCSS, err := staticFS.ReadFile("static/css/components.css")
	require.NoError(t, err)

	require.Contains(t, string(commonCSS), "--size-md: 2.75rem;")
	footerLinkRule := strings.SplitN(string(componentsCSS), ".site-footer a {", 2)
	require.Len(t, footerLinkRule, 2)
	footerLinkRule = strings.SplitN(footerLinkRule[1], "}", 2)
	require.Len(t, footerLinkRule, 2)
	require.Contains(t, footerLinkRule[0], "display: inline-block;")
	require.Contains(t, footerLinkRule[0], "min-width: var(--size-md);")
	require.Contains(t, footerLinkRule[0], "min-height: var(--size-md);")
	require.Contains(t, footerLinkRule[0], "line-height: var(--size-md);")
}
