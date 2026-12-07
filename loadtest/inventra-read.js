import http from "k6/http";
import { check, sleep } from "k6";
import { Rate, Trend } from "k6/metrics";

const failures = new Rate("inventra_request_failures");
const apiLatency = new Trend("inventra_api_latency", true);
const targetVUs = Math.max(1, Number(__ENV.TARGET_VUS || 1000));
const baseURL = (__ENV.INVENTRA_BASE_URL || "http://localhost:8080").replace(/\/$/, "");
const token = __ENV.INVENTRA_TOKEN || "";

export const options = {
  stages: [
    { duration: "1m", target: Math.max(1, Math.floor(targetVUs * 0.1)) },
    { duration: "1m", target: Math.max(1, Math.floor(targetVUs * 0.25)) },
    { duration: "2m", target: Math.max(1, Math.floor(targetVUs * 0.5)) },
    { duration: "2m", target: targetVUs },
    { duration: "2m", target: targetVUs },
    { duration: "1m", target: 0 },
  ],
  thresholds: {
    http_req_failed: ["rate<0.01"],
    http_req_duration: ["p(95)<1000"],
    inventra_request_failures: ["rate<0.01"],
    inventra_api_latency: ["p(95)<1000"],
  },
};

export function setup() {
  if (!token) throw new Error("Set INVENTRA_TOKEN to a valid test-user bearer token.");
  const host = new URL(baseURL).hostname;
  const productionHost = host === "touch-in.vercel.app" || host === "inventra-api-ik25.onrender.com";
  if (productionHost && __ENV.ALLOW_PRODUCTION_LOAD_TEST !== "true") {
    throw new Error("Refusing to load test production. Use staging, or explicitly set ALLOW_PRODUCTION_LOAD_TEST=true after approval.");
  }
  const health = http.get(`${baseURL}/health`, { tags: { endpoint: "health" } });
  if (health.status !== 200) throw new Error(`Health check failed: HTTP ${health.status}`);
  return { startedAt: new Date().toISOString() };
}

export default function () {
  const headers = { headers: { Authorization: `Bearer ${token}` }, timeout: "10s" };
  const endpoints = [
    "/products?limit=50",
    "/stock?limit=50",
    "/sales?limit=20",
    "/reports/low-stock",
  ];

  for (const path of endpoints) {
    const response = http.get(`${baseURL}${path}`, {
      ...headers,
      tags: { endpoint: path.split("?")[0] },
    });
    const ok = check(response, {
      "authenticated read returns 200": (r) => r.status === 200,
    });
    failures.add(!ok);
    apiLatency.add(response.timings.duration);
  }
  sleep(1);
}
