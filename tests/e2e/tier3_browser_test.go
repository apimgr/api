//go:build e2e

package e2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	cdpFetch "github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// visitAndRecord loads a path in a scripted tab and returns the tab context,
// its recorder and the rendered document.
func visitAndRecord(t *testing.T, path string) (context.Context, *pageRecorder, string) {
	t.Helper()
	ctx, rec := newTab(t, false)

	var html string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(suite.browserURL+path),
		chromedp.WaitReady("main", chromedp.ByQuery),
		chromedp.OuterHTML("html", &html),
	); err != nil {
		saveArtifacts(t, ctx, "tier3"+strings.ReplaceAll(path, "/", "-"))
		t.Fatalf("%s: load in the browser: %v", path, err)
	}
	return ctx, rec, html
}

// assertClean fails the test when the page logged a console error or any
// request failed or answered 4xx/5xx.
func assertClean(t *testing.T, ctx context.Context, path string, rec *pageRecorder) {
	t.Helper()
	failed := false
	for _, msg := range rec.consoleErrors() {
		failed = true
		t.Errorf("%s: JavaScript console error: %s", path, msg)
	}
	for _, msg := range rec.failedRequests() {
		failed = true
		t.Errorf("%s: request problem: %s", path, msg)
	}
	if failed {
		saveArtifacts(t, ctx, "tier3-dirty"+strings.ReplaceAll(path, "/", "-"))
	}
}

// TestTier3PagesLoadCleanly asserts every representative page loads with zero
// console errors and zero failed assets or XHRs.
func TestTier3PagesLoadCleanly(t *testing.T) {
	paths := []string{"/", "/categories"}
	categories, tools := requireFeatureInventory(t)
	for _, c := range categories {
		paths = append(paths, c.path)
	}
	for _, tool := range tools {
		paths = append(paths, tool.path)
	}
	for _, srv := range serverPages {
		paths = append(paths, srv.path)
	}
	paths = append(paths, "/server/healthz", "/server/docs/swagger", "/server/docs/graphql")

	seen := make(map[string]bool, len(paths))
	for _, path := range paths {
		if seen[path] {
			continue
		}
		seen[path] = true
		t.Run(path, func(t *testing.T) {
			ctx, rec, html := visitAndRecord(t, path)
			if !strings.Contains(html, "</main>") {
				t.Errorf("%s: page rendered no main element", path)
			}
			assertClean(t, ctx, path, rec)
		})
	}
}

// TestTier3InternalLinkCrawl starts at the home page, follows every internal
// link it can reach and fails on dead links and server errors.
func TestTier3InternalLinkCrawl(t *testing.T) {
	seeds := []string{"/", "/categories"}
	categories, _ := requireFeatureInventory(t)
	for _, c := range categories {
		seeds = append(seeds, c.path)
	}

	targets := map[string]string{}
	for _, seed := range seeds {
		ctx, _, _ := visitAndRecord(t, seed)

		var hrefs []string
		script := `Array.from(document.querySelectorAll('a[href]')).map(function (a) { return a.getAttribute('href'); })`
		if err := chromedp.Run(ctx, chromedp.Evaluate(script, &hrefs)); err != nil {
			t.Fatalf("%s: collect links: %v", seed, err)
		}
		for _, href := range hrefs {
			target, ok := internalPath(href)
			if !ok {
				continue
			}
			if _, exists := targets[target]; !exists {
				targets[target] = seed
			}
		}
	}

	if len(targets) == 0 {
		t.Fatal("crawl found no internal links to follow")
	}

	paths := make([]string, 0, len(targets))
	for target := range targets {
		paths = append(paths, target)
	}
	sort.Strings(paths)

	for _, path := range paths {
		resp, body := fetch(t, path, map[string]string{"Accept": "text/html"}, nil)
		switch {
		case resp.StatusCode == http.StatusNotFound:
			t.Errorf("%s: dead link from %s (HTTP 404)", path, targets[path])
		case resp.StatusCode >= 400:
			t.Errorf("%s: linked from %s and returned HTTP %d", path, targets[path], resp.StatusCode)
		case resp.StatusCode == http.StatusOK && strings.TrimSpace(body) == "":
			t.Errorf("%s: linked from %s and returned an empty body", path, targets[path])
		}
	}
}

// internalPath reduces an href to a same-origin request path, skipping
// fragments, external links and non-HTTP schemes.
func internalPath(href string) (string, bool) {
	href = strings.TrimSpace(href)
	if href == "" || strings.HasPrefix(href, "#") {
		return "", false
	}
	parsed, err := url.Parse(href)
	if err != nil {
		return "", false
	}
	if parsed.Scheme != "" && parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", false
	}
	if parsed.Host != "" {
		base, err := url.Parse(suite.browserURL)
		if err != nil || parsed.Host != base.Host {
			return "", false
		}
	}
	path := parsed.EscapedPath()
	if !strings.HasPrefix(path, "/") {
		return "", false
	}
	if parsed.RawQuery != "" {
		path += "?" + parsed.RawQuery
	}
	return path, true
}

// TestTier3StaticAssetsLoad asserts every asset the layout references is
// fetched successfully by the browser itself.
func TestTier3StaticAssetsLoad(t *testing.T) {
	ctx, rec, _ := visitAndRecord(t, "/")

	stylesheet := false
	script := false
	for _, requested := range rec.requestURLs() {
		if strings.Contains(requested, "/static/css/") {
			stylesheet = true
		}
		if strings.Contains(requested, "/static/js/") {
			script = true
		}
	}
	if !stylesheet {
		saveArtifacts(t, ctx, "tier3-assets")
		t.Error("/: the browser requested no stylesheet, so the page is unstyled")
	}
	if !script {
		saveArtifacts(t, ctx, "tier3-assets")
		t.Error("/: the browser requested no script, so the enhancement layer never loaded")
	}
	assertClean(t, ctx, "/", rec)
}

// TestTier3ThemeComputedStyles asserts the dark and light themes actually
// change the rendered colours, not just the html class.
func TestTier3ThemeComputedStyles(t *testing.T) {
	background := func(theme string) string {
		ctx, _ := newTab(t, false)
		if err := setThemeCookie(ctx, theme); err != nil {
			t.Fatalf("set theme cookie %q: %v", theme, err)
		}
		var color string
		script := `getComputedStyle(document.body).backgroundColor`
		if err := chromedp.Run(ctx,
			chromedp.Navigate(suite.browserURL+"/"),
			chromedp.WaitReady("main", chromedp.ByQuery),
			chromedp.Evaluate(script, &color),
		); err != nil {
			saveArtifacts(t, ctx, "tier3-theme-"+theme)
			t.Fatalf("read the computed background for theme %q: %v", theme, err)
		}
		return color
	}

	dark := background("dark")
	light := background("light")
	if dark == "" || light == "" {
		t.Fatalf("computed background colours are empty (dark=%q light=%q)", dark, light)
	}
	if dark == light {
		t.Errorf("dark and light both compute body background %q, so the theme has no visual effect", dark)
	}
}

// TestTier3AutoThemeRenders asserts the auto theme renders a usable page in
// the browser, completing the dark/light/auto set.
func TestTier3AutoThemeRenders(t *testing.T) {
	ctx, rec := newTab(t, false)
	if err := setThemeCookie(ctx, "auto"); err != nil {
		t.Fatalf("set the auto theme cookie: %v", err)
	}

	var classes, color string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(suite.browserURL+"/"),
		chromedp.WaitReady("main", chromedp.ByQuery),
		chromedp.AttributeValue("html", "class", &classes, nil, chromedp.ByQuery),
		chromedp.Evaluate(`getComputedStyle(document.body).backgroundColor`, &color),
	); err != nil {
		saveArtifacts(t, ctx, "tier3-theme-auto")
		t.Fatalf("render the auto theme: %v", err)
	}

	if !strings.Contains(classes, "theme-auto") {
		t.Errorf("auto theme: html class is %q, want it to contain theme-auto", classes)
	}
	if color == "" || color == "rgba(0, 0, 0, 0)" {
		t.Errorf("auto theme: body has no resolved background colour (%q)", color)
	}
	assertClean(t, ctx, "/", rec)
}

func TestTier3OrdinaryTabRemovesPreviousServiceWorkerState(t *testing.T) {
	ctx, rec := newTab(t, false)
	if err := chromedp.Run(ctx, chromedp.Navigate(suite.secureURL+"/"), chromedp.WaitReady("main", chromedp.ByQuery)); err != nil {
		t.Fatalf("load initial page: %v", err)
	}
	var originSecurity string
	if err := chromedp.Run(ctx, chromedp.Evaluate("location.origin + '|' + window.isSecureContext + '|' + Boolean(navigator.serviceWorker)", &originSecurity)); err != nil {
		t.Fatalf("inspect service-worker origin: %v", err)
	}
	var state string
	install := `(async () => {
  if (document.readyState !== 'complete') {
    await new Promise(resolve => window.addEventListener('load', resolve, { once: true }));
  }
  await new Promise(resolve => setTimeout(resolve, 300));
  const registration = await navigator.serviceWorker.register('/previous-sw.js', { scope: '/' });
  const appName = document.querySelector('meta[name="app-name"]')?.content || 'api';
  await caches.open(appName + '-cache-old-build');
  await caches.open(appName + '-other-app-state');
  const active = await Promise.race([
    navigator.serviceWorker.ready.then(async registration => {
      const worker = registration.active;
      if (worker && worker.state !== 'activated') {
        await Promise.race([
          new Promise(resolve => worker.addEventListener('statechange', resolve, { once: true })),
          new Promise(resolve => setTimeout(resolve, 3000))
        ]);
      }
      return worker && worker.state === 'activated';
    }),
    new Promise(resolve => setTimeout(() => resolve(false), 10000))
  ]);
  return [registration.scope, active, registration.installing && registration.installing.state,
    registration.waiting && registration.waiting.state, registration.active && registration.active.state].join('|');
})()`
	if err := chromedp.Run(ctx, chromedp.Evaluate(install, &state, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
		return params.WithAwaitPromise(true)
	})); err != nil {
		t.Fatalf("install previous worker state on %s: %v; failed requests=%v", originSecurity, err, rec.failedRequests())
	}
	if !strings.Contains(state, "|true|") {
		t.Fatalf("worker did not activate on %s: %q; failed requests=%v; console=%v", originSecurity, state, rec.failedRequests(), rec.consoleErrors())
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(suite.secureURL+"/"),
		chromedp.WaitReady("main", chromedp.ByQuery),
	); err != nil {
		t.Fatalf("reload ordinary tab: %v", err)
	}
	var cleaned bool
	check := `(async () => {
  for (let attempt = 0; attempt < 40; attempt++) {
    const registrations = await navigator.serviceWorker.getRegistrations();
    const appName = document.querySelector('meta[name="app-name"]')?.content || 'api';
    const names = await caches.keys();
    const cachesLeft = names.filter(name => name.startsWith(appName + '-cache-') || name === appName + '-offline-strings');
    if (registrations.length === 0 && cachesLeft.length === 0 && names.includes(appName + '-other-app-state')) return true;
    await new Promise(resolve => setTimeout(resolve, 50));
  }
  return false;
})()`
	if err := chromedp.Run(ctx, chromedp.Evaluate(check, &cleaned, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
		return params.WithAwaitPromise(true)
	})); err != nil {
		t.Fatalf("check ordinary-tab cleanup: %v", err)
	}
	if !cleaned {
		t.Fatal("ordinary tab retained a service worker registration or app cache")
	}
}

func TestTier3StaleServiceWorkerReplacesPreviousBuildAcrossTwoLoads(t *testing.T) {
	ctx, rec := newTab(t, false)
	if err := chromedp.Run(ctx,
		chromedp.Navigate(suite.secureURL+"/"),
		chromedp.WaitReady("main", chromedp.ByQuery),
	); err != nil {
		t.Fatalf("load initial page: %v", err)
	}
	previousLoad := rec.loadCount()
	oldWorker := `self.addEventListener('install', event => event.waitUntil((async () => {
  const cache = await caches.open('api-cache-old-build');
  await cache.put('/old-build-marker', new Response('previous build'));
})()));
self.addEventListener('activate', event => event.waitUntil(self.clients.claim()));
self.addEventListener('fetch', event => event.respondWith(fetch(event.request)));`
	chromedp.ListenTarget(ctx, func(event any) {
		paused, ok := event.(*cdpFetch.EventRequestPaused)
		if !ok || paused.Request == nil || !strings.HasSuffix(paused.Request.URL, "/previous-sw.js") {
			return
		}
		go func() {
			_ = chromedp.Run(ctx, cdpFetch.FulfillRequest(paused.RequestID, http.StatusOK).
				WithResponseHeaders([]*cdpFetch.HeaderEntry{{Name: "Content-Type", Value: "application/javascript; charset=utf-8"}}).
				WithBody(base64.StdEncoding.EncodeToString([]byte(oldWorker))))
		}()
	})
	if err := chromedp.Run(ctx, cdpFetch.Enable().WithPatterns([]*cdpFetch.RequestPattern{{
		URLPattern: "*://*/previous-sw.js",
	}})); err != nil {
		t.Fatalf("intercept the previous-build worker script: %v", err)
	}
	installPrevious := `(async () => {
  const registration = await navigator.serviceWorker.register('/previous-sw.js', { scope: '/' });
  const appName = document.querySelector('meta[name="app-name"]')?.content || 'api';
  await caches.open(appName + '-cache-old-build');
  const active = await Promise.race([
    (async () => {
      const ready = await navigator.serviceWorker.ready;
      for (let attempt = 0; attempt < 200; attempt++) {
        if (ready.active?.state === 'activated') return true;
        await new Promise(resolve => setTimeout(resolve, 50));
      }
      return false;
    })(),
    new Promise(resolve => setTimeout(() => resolve(false), 10000))
  ]);
  return [active, registration.active?.scriptURL || ''].join('|');
})()`
	var previousState string
	if err := chromedp.Run(ctx, chromedp.Evaluate(installPrevious, &previousState, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
		return params.WithAwaitPromise(true)
	})); err != nil || !strings.HasPrefix(previousState, "true|") {
		t.Fatalf("install previous-build worker: state=%q error=%v failed requests=%v", previousState, err, rec.failedRequests())
	}
	if err := chromedp.Run(ctx, cdpFetch.Disable()); err != nil {
		t.Fatalf("resume normal service-worker script requests: %v", err)
	}
	if err := emulateInstalledApp(ctx); err != nil {
		t.Fatalf("keep the test browser in installed-app mode: %v", err)
	}

	var installedMode bool
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`(() => {
  Object.defineProperty(navigator, 'standalone', { configurable: true, value: true });
  window.dispatchEvent(new Event('load'));
  return navigator.standalone === true;
		})()`, &installedMode),
	); err != nil || !installedMode {
		t.Fatalf("register the new build as an installed app: installed=%t error=%v", installedMode, err)
	}
	firstNewLoad := rec.loadCount()
	deadline := time.Now().Add(45 * time.Second)
	updateState := ""
	for time.Now().Before(deadline) {
		updateState = ""
		err := chromedp.Run(ctx, chromedp.Evaluate(`(async () => {
  const registration = await navigator.serviceWorker.getRegistration('/');
  if (registration?.active?.scriptURL.endsWith('/sw.js') && !registration.waiting) return 'activated';
  if (document.querySelector('.update-banner [data-update-now]')) return 'prompt';
  return '';
})()`, &updateState, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
			return params.WithAwaitPromise(true)
		}))
		if err == nil && (updateState == "prompt" || updateState == "activated") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if updateState == "prompt" {
		previousLoad = rec.loadCount()
		if err := chromedp.Run(ctx, chromedp.Click(".update-banner [data-update-now]", chromedp.ByQuery)); err != nil {
			t.Fatalf("accept service-worker update: %v", err)
		}
		if err := rec.waitForLoadAfter(ctx, previousLoad); err != nil {
			t.Fatalf("wait for service-worker update reload: %v", err)
		}
	} else if updateState != "activated" {
		t.Fatalf("new service worker never installed or activated; state=%q console=%v failed requests=%v", updateState, rec.consoleErrors(), rec.failedRequests())
	}

	previousLoad = rec.loadCount()
	if err := chromedp.Run(ctx,
		chromedp.Navigate(suite.secureURL+"/"),
		chromedp.WaitReady("main", chromedp.ByQuery),
	); err != nil {
		t.Fatalf("load the new build a second time: %v", err)
	}
	if err := rec.waitForLoadAfter(ctx, previousLoad); err != nil {
		t.Fatalf("wait for the second new-build load: %v", err)
	}

	var state string
	inspect := `(async () => {
  const appName = document.querySelector('meta[name="app-name"]')?.content || 'api';
  const appScript = Array.from(document.scripts).map(script => script.src).find(src => src.includes('/static/js/app.js')) || '';
  const stamp = new URL(appScript).searchParams.get('v') || '';
  const registration = await navigator.serviceWorker.getRegistration('/');
  const cachesInUse = (await caches.keys()).filter(name => name.startsWith(appName + '-cache-'));
  return [stamp, registration?.active?.scriptURL || '', cachesInUse.join(',')].join('|');
})()`
	if err := chromedp.Run(ctx, chromedp.Evaluate(inspect, &state, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
		return params.WithAwaitPromise(true)
	})); err != nil {
		t.Fatalf("inspect current-build worker state: %v", err)
	}
	fields := strings.SplitN(state, "|", 3)
	if len(fields) != 3 || fields[0] == "" || !strings.HasSuffix(fields[1], "/sw.js") || fields[2] != "api-cache-"+fields[0] {
		t.Fatalf("new build did not replace stale worker/cache across two loads: %q", state)
	}
	if rec.loadCount() < firstNewLoad+1 {
		t.Fatalf("new build was not loaded twice: first load=%d final load=%d", firstNewLoad, rec.loadCount())
	}
	assertClean(t, ctx, "/", rec)
}

func TestTier3ServiceWorkerRecoversAfterOfflineWindow(t *testing.T) {
	ctx, rec := newTab(t, false)
	if err := emulateInstalledApp(ctx); err != nil {
		t.Fatalf("emulate an installed app: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(suite.secureURL+"/"),
		chromedp.WaitReady("main", chromedp.ByQuery),
	); err != nil {
		t.Fatalf("load installed app: %v", err)
	}
	var workerReady bool
	ready := `(async () => {
  const registration = await navigator.serviceWorker.ready;
  for (let attempt = 0; attempt < 100; attempt++) {
    if (registration.active && navigator.serviceWorker.controller) return true;
    await new Promise(resolve => setTimeout(resolve, 50));
  }
  return false;
})()`
	if err := chromedp.Run(ctx, chromedp.Evaluate(ready, &workerReady, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
		return params.WithAwaitPromise(true)
	})); err != nil || !workerReady {
		t.Fatalf("wait for installed service worker: ready=%t error=%v", workerReady, err)
	}

	offlinePath := "/categories?offline-recovery-e2e=" + time.Now().Format("20060102150405.000000000")
	if suite.cmd == nil || suite.cmd.Process == nil {
		t.Fatal("test server process is unavailable")
	}
	if err := suite.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatalf("stop the server to create an unreachable navigation: %v", err)
	}
	blockedAt := time.Now()
	defer func() { _ = suite.cmd.Process.Signal(syscall.SIGCONT) }()
	if err := chromedp.Run(ctx, chromedp.Navigate(suite.secureURL+offlinePath)); err != nil {
		t.Fatalf("load synthesized service-worker fallback: %v", err)
	}
	var fallbackHTML string
	if err := chromedp.Run(ctx, chromedp.OuterHTML("html", &fallbackHTML)); err != nil {
		t.Fatalf("capture synthesized retry page: %v", err)
	}
	if !strings.Contains(fallbackHTML, "The site did not respond") ||
		!strings.Contains(fallbackHTML, `<meta name="color-scheme" content="dark light">`) ||
		!strings.Contains(fallbackHTML, `<meta http-equiv="refresh" content="10">`) ||
		!strings.Contains(fallbackHTML, offlinePath) {
		t.Fatalf("navigation did not show the synthesized retry page: %s", fallbackHTML)
	}
	if remaining := 10*time.Second - time.Since(blockedAt); remaining > 0 {
		if err := chromedp.Run(ctx, chromedp.Sleep(remaining)); err != nil {
			t.Fatalf("hold the navigation offline for ten seconds: %v", err)
		}
	}
	previousLoad := rec.loadCount()
	if err := suite.cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatalf("resume the server after the offline window: %v", err)
	}
	if err := rec.waitForLoadAfter(ctx, previousLoad); err != nil {
		t.Fatalf("wait for the automatic retry navigation: %v", err)
	}
	var recovered bool
	if err := chromedp.Run(ctx, chromedp.Evaluate(`location.pathname === '/categories' && document.querySelector('main h1') !== null && !document.querySelector('meta[http-equiv="refresh"]')`, &recovered)); err != nil || !recovered {
		t.Fatalf("service worker retry did not load the online page without a manual reload: recovered=%t error=%v", recovered, err)
	}

	offlineCtx, offlineRec := newTab(t, false)
	if err := emulateInstalledApp(offlineCtx); err != nil {
		t.Fatalf("emulate a second installed app: %v", err)
	}
	if err := chromedp.Run(offlineCtx,
		chromedp.Navigate(suite.secureURL+"/"),
		chromedp.WaitReady("main", chromedp.ByQuery),
	); err != nil {
		t.Fatalf("load the page before the offline window: %v", err)
	}
	var offlineWorkerReady bool
	if err := chromedp.Run(offlineCtx, chromedp.Evaluate(ready, &offlineWorkerReady, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
		return params.WithAwaitPromise(true)
	})); err != nil || !offlineWorkerReady {
		t.Fatalf("wait for the offline-window service worker: ready=%t error=%v", offlineWorkerReady, err)
	}
	if err := setBrowserOffline(offlineCtx, true); err != nil {
		t.Fatalf("take browser and service-worker requests offline: %v", err)
	}
	var offlineStateVisible bool
	if err := chromedp.Run(offlineCtx, chromedp.Poll(`!navigator.onLine && !document.getElementById('offline-indicator').hidden`, &offlineStateVisible)); err != nil || !offlineStateVisible {
		t.Fatalf("page did not show its offline state: visible=%t error=%v", offlineStateVisible, err)
	}
	if err := chromedp.Run(offlineCtx, chromedp.Sleep(10*time.Second)); err != nil {
		t.Fatalf("keep browser offline for the required window: %v", err)
	}
	if err := setBrowserOffline(offlineCtx, false); err != nil {
		t.Fatalf("restore browser and service-worker network: %v", err)
	}
	var offlinePageRecovered bool
	if err := chromedp.Run(offlineCtx, chromedp.Poll(`navigator.onLine && document.querySelector('main') !== null && document.getElementById('offline-indicator').hidden`, &offlinePageRecovered)); err != nil || !offlinePageRecovered {
		t.Fatalf("page did not recover its online state after the offline window: recovered=%t error=%v", offlinePageRecovered, err)
	}
	if errors := rec.consoleErrors(); len(errors) > 0 {
		t.Fatalf("page logged browser console errors after recovery: %v", errors)
	}
	if errors := offlineRec.consoleErrors(); len(errors) > 0 {
		t.Fatalf("page logged browser console errors after the offline window: %v", errors)
	}
}

func emulateInstalledApp(ctx context.Context) error {
	return chromedp.Run(ctx,
		emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "display-mode", Value: "standalone"}}),
		chromedp.ActionFunc(func(ctx context.Context) error {
			_, err := page.AddScriptToEvaluateOnNewDocument(`Object.defineProperty(navigator, 'standalone', { configurable: true, value: true });`).Do(ctx)
			return err
		}),
	)
}

func setBrowserOffline(ctx context.Context, offline bool) error {
	conditions := []*network.Conditions{{
		Offline:            offline,
		DownloadThroughput: -1,
		UploadThroughput:   -1,
	}}
	return chromedp.Run(ctx,
		network.OverrideNetworkState(offline, 0, 0, 0),
		chromedp.ActionFunc(func(ctx context.Context) error {
			_, err := network.EmulateNetworkConditionsByRule(conditions).
				WithEmulateOfflineServiceWorker(offline).Do(ctx)
			return err
		}),
	)
}

func TestTier3ProductionServiceWorkerActivates(t *testing.T) {
	ctx, rec := newTab(t, false)
	if err := chromedp.Run(ctx, chromedp.Navigate(suite.secureURL+"/"), chromedp.WaitReady("main", chromedp.ByQuery)); err != nil {
		t.Fatalf("load secure page: %v", err)
	}
	var state string
	script := `(async () => {
  if (document.readyState !== 'complete') {
    await new Promise(resolve => window.addEventListener('load', resolve, { once: true }));
  }
  await new Promise(resolve => setTimeout(resolve, 300));
  const registration = await navigator.serviceWorker.register('/sw.js', { scope: '/' });
  const active = await Promise.race([
    navigator.serviceWorker.ready.then(async readyRegistration => {
      const worker = readyRegistration.active;
      if (worker && worker.state !== 'activated') {
        await Promise.race([
          new Promise(resolve => worker.addEventListener('statechange', resolve, { once: true })),
          new Promise(resolve => setTimeout(resolve, 3000))
        ]);
      }
      return worker && worker.state === 'activated';
    }),
    new Promise(resolve => setTimeout(() => resolve(false), 10000))
  ]);
  const variant = 'dark.en.e0p0a0';
  registration.active.postMessage({ type: 'OFFLINE_VARIANT', variant });
  const appName = document.querySelector('meta[name="app-name"]')?.content || 'api';
  const variantURL = new URL('/__offline/current-variant', location.origin).href;
  const readVariant = async () => {
    const cacheName = (await caches.keys()).find(name => name.startsWith(appName + '-cache-'));
    if (!cacheName) return '';
    const stored = await (await caches.open(cacheName)).match(variantURL);
    return stored ? stored.text() : '';
  };
  let storedVariant = '';
  for (let attempt = 0; attempt < 40 && !storedVariant; attempt++) {
    storedVariant = await readVariant();
    if (!storedVariant) await new Promise(resolve => setTimeout(resolve, 50));
  }
  await registration.unregister();
  const variantAfterUnregister = await readVariant();
  return [active, registration.active && registration.active.state, storedVariant, variantAfterUnregister].join('|');
})()`
	if err := chromedp.Run(ctx, chromedp.Evaluate(script, &state, func(params *runtime.EvaluateParams) *runtime.EvaluateParams {
		return params.WithAwaitPromise(true)
	})); err != nil {
		t.Fatalf("register production worker: %v", err)
	}
	if !strings.HasPrefix(state, "true|activated|dark.en.e0p0a0|dark.en.e0p0a0") {
		t.Fatalf("production worker did not activate or persist the offline variant: %q; console=%v", state, rec.consoleErrors())
	}
}

// TestTier3MobileViewport asserts the 375x812 mobile viewport renders without
// horizontal overflow and keeps the navigation reachable.
func TestTier3MobileViewport(t *testing.T) {
	paths := []string{"/", "/categories", "/text", "/text/uuid"}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			ctx, rec := newTab(t, false)

			var overflow bool
			var navCount int
			overflowScript := `document.documentElement.scrollWidth > document.documentElement.clientWidth`
			navScript := `document.querySelectorAll('nav a').length`
			if err := chromedp.Run(ctx,
				emulation.SetDeviceMetricsOverride(375, 812, 2, true),
				chromedp.Navigate(suite.browserURL+path),
				chromedp.WaitReady("main", chromedp.ByQuery),
				chromedp.Evaluate(overflowScript, &overflow),
				chromedp.Evaluate(navScript, &navCount),
			); err != nil {
				saveArtifacts(t, ctx, "tier3-mobile"+strings.ReplaceAll(path, "/", "-"))
				t.Fatalf("%s: render at 375x812: %v", path, err)
			}

			if overflow {
				saveArtifacts(t, ctx, "tier3-mobile"+strings.ReplaceAll(path, "/", "-"))
				t.Errorf("%s: page scrolls horizontally at 375x812", path)
			}
			if navCount == 0 {
				t.Errorf("%s: no navigation links are reachable at 375x812", path)
			}
			assertClean(t, ctx, path, rec)
		})
	}
}

// TestTier3APIDocsPagesRender asserts the Swagger UI and GraphiQL pages boot
// in a real browser and describe the routes the server serves.
func TestTier3APIDocsPagesRender(t *testing.T) {
	t.Run("swagger", func(t *testing.T) {
		ctx, rec, html := visitAndRecord(t, "/server/docs/swagger")
		if !strings.Contains(strings.ToLower(html), "swagger") {
			saveArtifacts(t, ctx, "tier3-swagger")
			t.Error("/server/docs/swagger: page does not render the Swagger UI")
		}
		assertClean(t, ctx, "/server/docs/swagger", rec)
	})

	t.Run("graphql", func(t *testing.T) {
		ctx, rec, html := visitAndRecord(t, "/server/docs/graphql")
		if !strings.Contains(strings.ToLower(html), "graphql") {
			saveArtifacts(t, ctx, "tier3-graphql")
			t.Error("/server/docs/graphql: page does not render the GraphQL explorer")
		}
		assertClean(t, ctx, "/server/docs/graphql", rec)
	})
}

// TestTier3UUIDToolInteraction drives the UUID generator exactly as a user
// does and asserts the enhanced flow produces a real UUID.
func TestTier3UUIDToolInteraction(t *testing.T) {
	ctx, rec := newTab(t, false)

	var result string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(suite.browserURL+"/text/uuid"),
		chromedp.WaitReady("#uuid-form", chromedp.ByID),
	); err != nil {
		saveArtifacts(t, ctx, "tier3-uuid")
		t.Fatalf("/text/uuid: load the UUID form in the browser: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.Click(".cookie-banner .btn-primary", chromedp.ByQuery),
		chromedp.WaitNotPresent(".cookie-banner", chromedp.ByQuery),
	); err != nil {
		saveArtifacts(t, ctx, "tier3-uuid-consent")
		t.Fatalf("/text/uuid: accept first-visit consent before using the covered form: %v", err)
	}
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible("#uuid-form button[type=submit]", chromedp.ByQuery),
		chromedp.Click("#uuid-form button[type=submit]", chromedp.ByQuery),
	); err != nil {
		saveArtifacts(t, ctx, "tier3-uuid")
		t.Fatalf("/text/uuid: submit the UUID form in the browser: %v", err)
	}
	var state string
	if err := chromedp.Run(ctx, chromedp.Evaluate(`JSON.stringify({readyState: document.readyState, templateHandler: typeof executeToolTemplate, resultHidden: document.querySelector('#uuid-result')?.hidden, buttonDisabled: document.querySelector('#uuid-form button[type=submit]')?.disabled})`, &state)); err != nil {
		t.Fatalf("/text/uuid: inspect browser state after submission: %v", err)
	}
	var resultReady bool
	if err := chromedp.Run(ctx,
		chromedp.Poll(`document.querySelector('#uuid-result')?.textContent.trim().length > 0`, &resultReady),
		chromedp.Text("#uuid-result", &result, chromedp.ByID),
	); err != nil {
		saveArtifacts(t, ctx, "tier3-uuid")
		t.Fatalf("/text/uuid: wait for the generated UUID in the browser: %v (browser state after submission: %s; requests: %v; console errors: %v; failed requests: %v)", err, state, rec.requestURLs(), rec.consoleErrors(), rec.failedRequests())
	}

	var payload struct {
		Data struct {
			UUID string `json:"uuid"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(result), &payload); err != nil {
		fields := strings.Fields(result)
		if len(fields) > 0 {
			payload.Data.UUID = fields[0]
		}
	}
	if payload.Data.UUID == "" {
		saveArtifacts(t, ctx, "tier3-uuid")
		t.Fatal("/text/uuid: the result panel is empty after submitting the form")
	}
	if !uuidPattern.MatchString(payload.Data.UUID) {
		saveArtifacts(t, ctx, "tier3-uuid")
		t.Errorf("/text/uuid: result %q does not contain a UUID", result)
	}
	assertClean(t, ctx, "/text/uuid", rec)
}

// TestTier3ToolFormsAreWired asserts every registered tool form is wired
// to something that can produce a result in the browser.
func TestTier3ToolFormsAreWired(t *testing.T) {
	_, tools := requireFeatureInventory(t)
	for _, tool := range tools {
		t.Run(tool.path, func(t *testing.T) {
			ctx, rec, html := visitAndRecord(t, tool.path)
			if !strings.Contains(html, "<form") {
				t.Skipf("%s: page has no form", tool.path)
			}
			wiring := []string{
				"data-endpoint",
				"data-template",
				"data-body-endpoint",
				"data-query-post-endpoint",
				"data-image-template",
				"action=",
			}
			wired := false
			for _, attr := range wiring {
				if strings.Contains(html, attr) {
					wired = true
					break
				}
			}
			for _, legacy := range []string{"datetime-form", "network-ip-form", "password-form", "uuid-form"} {
				if strings.Contains(html, `id="`+legacy+`"`) {
					wired = true
					break
				}
			}
			if !wired {
				saveArtifacts(t, ctx, "tier3-form"+strings.ReplaceAll(tool.path, "/", "-"))
				t.Errorf("%s: the form is wired to neither an API endpoint nor a native action", tool.path)
			}
			assertClean(t, ctx, tool.path, rec)
		})
	}
}

// TestTier3ToolFeatureInteractions submits every registered tool form in the
// scripted browser and requires the page to reach its API endpoint and render
// a result or a user-facing error.
func TestTier3ToolFeatureInteractions(t *testing.T) {
	_, tools := requireFeatureInventory(t)
	for _, tool := range tools {
		t.Run(tool.path, func(t *testing.T) {
			ctx, rec, html := visitAndRecord(t, tool.path)
			if !strings.Contains(html, `class="tool-form`) {
				t.Skipf("%s: page has no registered interactive tool form", tool.path)
			}
			if err := submitToolForm(ctx, rec, false, tool.path, html); err != nil {
				saveArtifacts(t, ctx, "tier3-submit"+strings.ReplaceAll(tool.path, "/", "-"))
				t.Fatalf("%s: interact with tool form: %v", tool.path, err)
			}
			if !recordedAPIRequest(rec) {
				t.Errorf("%s: tool interaction did not reach an API endpoint", tool.path)
			}
			var main string
			if err := chromedp.Run(ctx, chromedp.Evaluate(`document.querySelector("main")?.outerHTML ?? ""`, &main)); err != nil {
				t.Fatalf("%s: inspect tool response: %v", tool.path, err)
			}
			if !strings.Contains(main, `class="tool-result`) && !strings.Contains(main, `class="tool-result-image`) && !strings.Contains(main, `class="tool-server-result-error"`) && !strings.Contains(main, `role="alert"`) {
				saveArtifacts(t, ctx, "tier3-result"+strings.ReplaceAll(tool.path, "/", "-"))
				t.Errorf("%s: browser interaction rendered neither a result nor an error (responses: %v)", tool.path, rec.responseSummaries(tool.path))
			}
			assertClean(t, ctx, tool.path, rec)
		})
	}
}

// TestTier3HermeticOrigins asserts the browser never reaches outside the
// server under test while rendering the site.
func TestTier3HermeticOrigins(t *testing.T) {
	base, err := url.Parse(suite.browserURL)
	if err != nil {
		t.Fatalf("parse the server URL: %v", err)
	}

	for _, path := range []string{"/", "/text/uuid", "/server/docs/swagger", "/server/docs/graphql"} {
		t.Run(path, func(t *testing.T) {
			ctx, rec, _ := visitAndRecord(t, path)
			for _, requested := range rec.requestURLs() {
				parsed, err := url.Parse(requested)
				if err != nil {
					continue
				}
				switch parsed.Scheme {
				case "data", "blob", "about", "chrome", "chrome-extension":
					continue
				}
				if parsed.Host != base.Host {
					saveArtifacts(t, ctx, "tier3-egress"+strings.ReplaceAll(path, "/", "-"))
					t.Errorf("%s: page requested the external origin %s", path, requested)
				}
			}
		})
	}
}

// TestTier3ErrorPageThemed asserts a 404 renders the themed error page in a
// real browser, with no console noise and no stack trace.
func TestTier3ErrorPageThemed(t *testing.T) {
	ctx, rec := newTab(t, false)

	var html string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(suite.browserURL+"/this-route-does-not-exist-e2e"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.OuterHTML("html", &html),
	); err != nil {
		saveArtifacts(t, ctx, "tier3-404")
		t.Fatalf("load an unknown route: %v", err)
	}

	if !strings.Contains(html, `<link rel="stylesheet"`) {
		saveArtifacts(t, ctx, "tier3-404")
		t.Error("404 page is not themed: it references no site stylesheet (PART 16)")
	}
	if strings.Contains(html, "goroutine") || strings.Contains(html, "panic:") {
		t.Error("404 page leaks a stack trace")
	}
	for _, msg := range rec.consoleErrors() {
		t.Errorf("404 page: JavaScript console error: %s", msg)
	}
}

func TestTier3ProtectedDebug500PageThemed(t *testing.T) {
	ctx, rec := newTab(t, false)
	var html string
	if err := chromedp.Run(ctx,
		network.SetExtraHTTPHeaders(network.Headers{"Authorization": "Bearer " + suite.operatorToken}),
		chromedp.Navigate(suite.browserURL+"/debug/error500"),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.OuterHTML("html", &html),
	); err != nil {
		saveArtifacts(t, ctx, "tier3-500")
		t.Fatalf("load the protected debug 500 page: %v", err)
	}
	if !strings.Contains(html, "500") || !strings.Contains(html, `<link rel="stylesheet"`) {
		saveArtifacts(t, ctx, "tier3-500")
		t.Error("protected debug 500 response is not a themed 500 page")
	}
	if strings.Contains(html, "goroutine") || strings.Contains(html, "panic:") {
		t.Error("protected debug 500 page leaks a stack trace")
	}
	for _, msg := range rec.consoleErrors() {
		t.Errorf("500 page: JavaScript console error: %s", msg)
	}
}
