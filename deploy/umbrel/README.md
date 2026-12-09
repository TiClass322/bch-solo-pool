# Umbrel Community App Store Packaging

These manifests let hobbyists (Bitaxe / NerdQAxe / home ASIC owners) install `bch-solo-pool` on UmbrelOS via a GitHub-based **Umbrel Community App Store**.

## Quick Setup

1. Publish the multi-arch container image (`linux/amd64` and `linux/arm64` for Raspberry Pi / Umbrel Home) to GHCR:
   ```bash
   docker buildx build --platform linux/amd64,linux/arm64 \
     -t ghcr.io/ticlass322/bch-solo-pool:latest --push .
   ```
2. Create a repository from [umbrel-community-app-store](https://github.com/getumbrel/umbrel-community-app-store) and copy `umbrel-app.yml` + `docker-compose.yml` into `bch-solo-pool/`.
3. In Umbrel Dashboard → **App Store** → `...` → **Community App Stores**, paste your store repository URL and click **Add**.
4. Point your miner to `stratum+tcp://<umbrel-ip>:3333` and open the live dashboard on port `8080`.
