# DEAMON Mobile PWA (< 200 KB)

The canonical Mobile PWA source lives in `demon-core/pkg/pwa/web/` and is compiled directly into the `demon` Go binary (total asset footprint ~19 KB uncompressed).

## Installing on Your Phone
1. Open `https://<your-tunnel-domain>/app/` in Chrome (Android) or Safari (iOS).
2. Enter your 12-character `DEMON_TOKEN` once.
3. Tap **Add to Home Screen** / **Install App**.

## Live Self-Upgrade Without Recompiling
If DEAMON (or X) updates UI files directly into `~/.demon/pwa-override/` (or `DEMON_PWA_DIR`), `demon` serves those updated files immediately with zero restart required. For permanent source upgrades, edit `demon-core/pkg/pwa/web/` and push to branch `Deamon`.
