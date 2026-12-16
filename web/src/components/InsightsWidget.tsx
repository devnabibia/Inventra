import { useState } from 'react';

export interface InsightsProps {
  todayRevenue: number;
  ordersToday: number;
  productCount: number;
  lowStockCount: number;
  apiBase?: string;
}

const money = (value: number) =>
  new Intl.NumberFormat('en-KE', { style: 'currency', currency: 'KES', maximumFractionDigits: 0 })
    .format(Number.isFinite(value) ? value : 0);

export default function InsightsWidget({
  todayRevenue, ordersToday, productCount, lowStockCount,
}: InsightsProps) {
  const [expanded, setExpanded] = useState(false);
  const stockHealthy = lowStockCount === 0;

  return (
    <section className="react-insights panel" aria-label="Business operations summary">
      <div className="react-insights-copy">
        <p>A quick read of your business activity.</p>
      </div>
      <div className="react-insights-stats">
        <div><span>Revenue today</span><strong>{money(todayRevenue)}</strong></div>
        <div><span>Orders today</span><strong>{Number.isFinite(ordersToday) ? ordersToday : 0}</strong></div>
        <div><span>Products</span><strong>{Number.isFinite(productCount) ? productCount : 0}</strong></div>
        <div><span>Stock alerts</span><strong className={stockHealthy ? 'is-healthy' : 'is-warning'}>{Number.isFinite(lowStockCount) ? lowStockCount : 0}</strong></div>
      </div>
      <div className="react-insights-footer">
        <div className="react-health-group" aria-live="polite">
          <span className={'pulse-status ' + (stockHealthy ? 'healthy' : 'warning')}>
            <i aria-hidden="true" />
            {stockHealthy ? 'Stock levels look healthy' : lowStockCount + ' item' + (lowStockCount === 1 ? '' : 's') + ' need attention'}
          </span>
        </div>
        <button type="button" className="text-button" onClick={() => setExpanded(value => !value)} aria-expanded={expanded}>
          {expanded ? 'Hide details' : 'How is this calculated?'}
        </button>
      </div>
      {expanded && (
        <p className="react-insights-detail">
          Revenue and orders use completed sales recorded today. Product and stock figures reflect the latest data loaded in Inventra.
        </p>
      )}
    </section>
  );
}
