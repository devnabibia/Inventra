# TouchIn dashboard

Svelte 5 + Vite frontend for the TouchIn Go API.

## Local development

Start the API from the repository root:

```bash
go run .
```

In another terminal:

```bash
cd web
cp .env.example .env
npm install
npm run dev
```

Open http://localhost:5173. The Vite development server proxies `/api` requests to `http://localhost:8080`.

Create an account from the sign-up screen. Registration creates a separate business tenant and owner session.

## Production deployment

Deploy this `web` directory as the frontend project root (for example, on Vercel). Use:

- Build command: `npm run build`
- Output directory: `dist`
- Install command: `npm install`

Set `VITE_API_BASE_URL` to the public TouchIn API origin, for example `https://api.example.com` (no trailing slash). Configure the API's `CORS_ORIGINS` environment variable with the exact frontend origin, such as `https://dashboard.example.com`.

The frontend stores the bearer session in browser local storage. Use HTTPS, keep the API origin trusted, and never expose the legacy default-tenant API key in frontend environment variables.
