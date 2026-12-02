// fork: tells the server the browser's time zone (the lm_tz cookie, read
// by cmd/fork_dashboard.go) for pages that bucket by local days; reloads
// when it changed. At most once per time zone and session, so a browser
// that refuses cookies doesn't loop.

const TZ_COOKIE = 'lm_tz';

export function syncTimeZone() {
  const tz = Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC';
  let cookieTZ = (document.cookie.split('; ').find((c) => c.startsWith(`${TZ_COOKIE}=`)) || '').slice(TZ_COOKIE.length + 1);
  try {
    cookieTZ = decodeURIComponent(cookieTZ);
  } catch {
    cookieTZ = '';
  }
  if (cookieTZ !== tz && sessionStorage.getItem('lm_tz_reloaded') !== tz) {
    document.cookie = `${TZ_COOKIE}=${encodeURIComponent(tz)}; path=/; max-age=31536000; samesite=lax`;
    sessionStorage.setItem('lm_tz_reloaded', tz);
    window.location.reload();
  }
}
