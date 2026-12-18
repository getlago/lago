# Run the local AI billing demo

See real usage become a charge without a Lago account or Cloud credentials. This disposable local demo is for evaluation; you can use managed Lago Cloud for your application without operating billing infrastructure.

## Start here

Install Docker with Compose, `curl`, and `jq`, and start Docker. From a new directory:

```sh
git clone --depth 1 https://github.com/getlago/lago.git
cd lago
./examples/agentic-ai-demo/run.sh
```

If you already cloned this repository, run the last command from its root. The first run downloads the Lago image. The script creates an isolated organization, sends three illustrative AI requests, and verifies:

- 5,000 input tokens × $0.000002 = $0.01.
- 1,250 output tokens × $0.000008 = $0.01.
- Total usage charge: **$0.02**, unchanged after retrying one event.

Open http://localhost:8080 with `agentic-ai-demo@example.local` / `agentic-ai-demo-local-password`. These credentials belong only to the disposable demo. If a port is occupied, set `LAGO_DEMO_UI_PORT` and `LAGO_DEMO_API_PORT` before running.

## Continue with the CLI

[Install the Lago CLI](https://getlago.com/docs/guide/lago-cli/overview#install), then connect it to the running demo. Use a temporary configuration so this walkthrough does not change your existing Lago profiles:

```sh
export LAGO_CONFIG_FILE="$(mktemp -d)/config.toml"
lago init --region self-hosted --api-url http://127.0.0.1:3001 \
  --api-key d3d08c5a7c5944c7b54120921f2fcb77f9c1aa43c78217d9 \
  --mode test --insecure
lago whoami --output json
lago doctor
```

The API key above is the public, disposable key configured in this demo's `compose.yml`. Adjust port `3001` if you set `LAGO_DEMO_API_PORT`. `--insecure` is required for this loopback HTTP instance; use HTTPS for remote instances. `--mode test` labels the profile and does not create a sandbox.

Now follow [Verify your first usage charge](https://getlago.com/docs/guide/lago-cli/overview#verify-your-first-usage-charge) in the same shell, using this local profile. That separate example should produce **1 request × $1 = $1** before tax, with unchanged usage after retrying the original event. Do not rerun its setup with the same identifiers.

These checks verify usage charges and duplicate protection, not payment collection, taxes, credits, or the full invoice lifecycle.

## Clean up

From the repository root:

```sh
./examples/agentic-ai-demo/run.sh --cleanup
```
