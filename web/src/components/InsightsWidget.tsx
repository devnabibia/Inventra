import { useState } from 'react';

export interface InsightsProps {
  todayRevenue: number;
  ordersToday: number;
  productCount: number;
  lowStockCount: number;
}

const money = (value: number) =>
  new Intl.NumberFormat('en-KE', {
    style: 'currency',
    currency: 'KES',
    maximumFractionDigits: 0,
  }).format(Number.isFinite(value) ? value : 0);

export default function InsightsWidget({
  todayRevenue,
  ordersToday,
  productCount,
  lowStockCount,
}: InsightsProps) {
  const [expanded, setExpanded] = useState(false);
  const stockHealthy = lowStockCount === 0;

  return (
    <section className="react-insights panel" aria-labelledby="react-insights-title">
      <div className="react-insights-copy">
        <span className="react-insights-kicker">REACT + TYPESCRIPT</span>
        <h3 id="react-insights-title">Operations pulse</h3>
        <p>A quick read of your live business activity.</p>
      </div>
      <div className="react-insights-stats">
        <div><span>Revenue today</span><strong>{money(todayRevenue)}</strong></div>
        <div><span>Orders today</span><strong>{ordersToday}</strong></div>
        <div><span>Products</span><strong>{productCount}</strong></div>
        <div><span>Stock alerts</span><strong className={stockHealthy ? 'is-healthy' : 'is-warning'}>{lowStockCount}</strong></div>
      </div>
      <div className="react-insights-footer">
        <span className={stockHealthy ? 'pulse-status healthy' : 'pulse-status warning'}>
          <i aria-hidden="true" />
          {stockHealthy ? 'Stock levels look healthy' : `${lowStockCount} item${lowStockCount === 1 ? '' : 's'} need attention`}
        </span>
        <button type="button" className="text-button" onClick={() => setExpanded((value) => !value)} aria-expanded={expanded}>
          {expanded ? 'Hide details' : 'How is this calculated?'}
        </button>
      </div>
      {expanded && (
        <p className="react-insights-detail">
          Revenue and orders use completed sales recorded today. Product and stock figures reflect the latest data loaded in TouchIn.
        </p>
      )}
    </section>
  );
}
