# Inventra desktop app

Inventra Desktop packages the existing Svelte dashboard in a native Tauri 2 window. It uses the same hosted Go API, PostgreSQL data, business accounts, roles and tenant isolation as the web and Android clients. The desktop app does not create a separate database.

## Supported installers

- Windows: NSIS `.exe` installer and MSI
- macOS: DMG
- Linux: AppImage and DEB

Installers are built by the **Desktop App** GitHub Actions workflow for pushes to `master`, pull requests and manual runs. Each operating system uploads its own workflow artifact.

## Run locally on Windows

Install Node.js 22, Rust (MSVC toolchain), and Microsoft C++ Build Tools with the Desktop development with C++ workload.

From the repository root:

```powershell
cd web
npm install
$env:VITE_API_BASE_URL = "https://inventra-api-ik25.onrender.com"
npm run desktop:icons
npm run desktop:dev
```

To build a Windows installer:

```powershell
$env:VITE_API_BASE_URL = "https://inventra-api-ik25.onrender.com"
npm run desktop:icons
npm run desktop:build
```

Installer files are written under `web/src-tauri/target/release/bundle/`.

## Local development

Run the Go API separately with `go run .`, then start the Tauri app with:

```powershell
cd web
$env:VITE_API_BASE_URL = "http://localhost:8080"
npm install
npm run desktop:icons
npm run desktop:dev
```

For local API development, the desktop security policy permits `http://localhost:8080` and the Go API allowlists the Tauri local origin. The production desktop workflow builds against the hosted API.

## Security and data

- Users sign in with their existing Inventra account.
- Authentication remains bearer-session based; no API key or database credentials are embedded in the desktop app.
- Data and permissions are enforced by the Go API and PostgreSQL.
- The desktop WebView stores its own login session locally on that computer. Sign out on shared computers.
- Online connectivity is required for server-backed operations. Existing offline POS queue support remains available where the browser storage APIs are supported.

The API explicitly permits the Tauri local application origins for CORS. CORS is not an authentication mechanism; every protected API route still requires a valid user session and tenant membership.
