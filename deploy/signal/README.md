# Deploy Your Own AltDrive Signaling Endpoint to AltEngine

One-click deployment of a lightweight AltEngine Channel + Function that enables **simultaneous QUIC UDP hole-punching** across NAT routers—without exposing any AltEngine API key on your machines and with **0 bytes of file data** passing through AltEngine.

## 1. One-Click Deploy to AltEngine

Open this link in your browser (uses your own AltEngine org):

**https://console.altengine.net/deploy?manifest=https://raw.githubusercontent.com/altlimit/altdrive/main/deploy/signal/altengine.json**

After deploying, open the deployed site URL—it displays your exact one-line setup command:

```bash
altdrive signal setup https://<your-slug>-fn.altengine.app/signal
```

Running `altdrive signal setup` verifies the endpoint and permanently saves `"signal_url"` into `~/.config/altdrive/config.json`, so **every future `altdrive share`, `altdrive mount`, and `altdrive daemon` uses it automatically**.

## 2. Or Deploy From CLI (Automatically Updates `~/.config/altdrive/config.json`)

```bash
# Against hosted AltEngine (requires `altengine` CLI):
altdrive signal deploy

# Or against local `altengine dev` (:9191):
altdrive signal deploy --local
```
