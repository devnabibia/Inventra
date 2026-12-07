import { useEffect, useState } from 'react';

export interface InsightsProps {
  todayRevenue: number;
  ordersToday: number;
  productCount: number;
  lowStockCount: number;
  apiBase?: string;
}

type HealthState = 'checking' | 'online' | 'degraded' | 'offline';

const money = (value: number) =>
  new Intl.NumberFormat('en-KE', { style: 'currency', currency: 'KES', maximumFractionDigits: 0 })
    .format(Number.isFinite(value) ? value : 0);

function useApiHealth(apiBase = '/api') {
  const [status, setStatus] = useState<HealthState>('checking');
  const [checkedAt, setCheckedAt] = useState<Date | null>(null);

  useEffect(() => {
    let active = true;
    let inFlight = false;
    const endpoint = apiBase.replace(/\/$/, '') + '/health';

    const check = async () => {
      if (!active || inFlight) return;
      if (!navigator.onLine) {
        setStatus('offline');
        setCheckedAt(new Date());
        return;
      }
      inFlight = true;
      const controller = new AbortController();
      const timeout = window.setTimeout(() => controller.abort(), 5000);
      try {
        const response = await fetch(endpoint, {
          method: 'GET',
          cache: 'no-store',
          headers: { Accept: 'application/json' },
          signal: controller.signal,
        });
        const payload: unknown = await response.json().catch(() => null);
        const healthy = response.ok && typeof payload === 'object' && payload !== null
          && 'status' in payload && payload.status === 'ok';
        if (active) setStatus(healthy ? 'online' : 'degraded');
      } catch {
        if (active) setStatus('offline');
      } finally {
        window.clearTimeout(timeout);
        inFlight = false;
        if (active) setCheckedAt(new Date());
      }
    };

    const handleOnline = () => { void check(); };
    const handleOffline = () => { setStatus('offline'); setCheckedAt(new Date()); };
    void check();
    const interval = window.setInterval(() => { void check(); }, 30000);
    window.addEventListener('online', handleOnline);
    window.addEventListener('offline', handleOffline);
    return () => {
      active = false;
      window.clearInterval(interval);
      window.removeEventListener('online', handleOnline);
      window.removeEventListener('offline', handleOffline);
    };
  }, [apiBase]);

  return { status, checkedAt };
}

const healthCopy: Record<HealthState, string> = {
  checking: 'Checking API connection',
  online: 'API connection healthy',
  degraded: 'API responded with an issue',
  offline: 'API is unreachable',
};

export default function InsightsWidget({
  todayRevenue, ordersToday, productCount, lowStockCount, apiBase = '/api',
}: InsightsProps) {
  const [expanded, setExpanded] = useState(false);
  const { status: apiStatus, checkedAt } = useApiHealth(apiBase);
  const stockHealthy = lowStockCount === 0;

  return (
    <section className="react-insights panel" aria-labelledby="react-insights-title">
      <div className="react-insights-copy">
        <span className="react-insights-kicker">REACT + TYPESCRIPT</span>
        <h3 id="react-insights-title">Operations pulse</h3>
        <p>A quick read of your business activity and service connection.</p>
      </div>
      <div className="react-insights-stats">
        <div><span>Revenue today</span><strong>{money(todayRevenue)}</strong></div>
        <div><span>Orders today</span><strong>{Number.isFinite(ordersToday) ? ordersToday : 0}</strong></div>
        <div><span>Products</span><strong>{Number.isFinite(productCount) ? productCount : 0}</strong></div>
        <div><span>Stock alerts</span><strong className={stockHealthy ? 'is-healthy' : 'is-warning'}>{Number.isFinite(lowStockCount) ? lowStockCount : 0}</strong></div>
      </div>
      <div className="react-insights-footer">
        <div className="react-health-group" aria-live="polite">
          <span className={'pulse-status api-' + apiStatus}>
            <i aria-hidden="true" />{healthCopy[apiStatus]}
          </span>
          <span className={'pulse-status ' + (stockHealthy ? 'healthy' : 'warning')}>
            <i aria-hidden="true" />
            {stockHealthy ? 'Stock levels look healthy' : lowStockCount + ' item' + (lowStockCount === 1 ? '' : 's') + ' need attention'}
          </span>
          <span className="react-health-checked">
            {checkedAt ? 'Checked ' + checkedAt.toLocaleTimeString('en-KE', { hour: '2-digit', minute: '2-digit' }) : 'Waiting for first check'}
          </span>
        </div>
        <button type="button" className="text-button" onClick={() => setExpanded(value => !value)} aria-expanded={expanded}>
          {expanded ? 'Hide details' : 'How is this calculated?'}
        </button>
      </div>
      {expanded && (
        <p className="react-insights-detail">
          API availability is checked every 30 seconds with a five-second timeout. Revenue and orders use completed sales recorded today. Product and stock figures reflect the latest data loaded in TouchIn. A failed health check does not interrupt checkout or change stored sales.
        </p>
      )}
    </section>
  );
}
