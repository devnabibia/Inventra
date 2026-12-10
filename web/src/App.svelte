<script>
  import { onMount, tick } from 'svelte';
  import { Capacitor } from '@capacitor/core';
  import { BarcodeScanner } from '@capacitor-mlkit/barcode-scanning';
  import { mountReactInsights } from './react-insights';
  import PlatformAdmin from './components/PlatformAdmin.svelte';
  import { queueSale, queuedSales, updateQueuedSale, removeQueuedSale, saveSnapshot, loadSnapshot } from './offline-queue.js';

  const API_BASE = (import.meta.env.VITE_API_BASE_URL || '/api').replace(/\/$/, '');
  const money = (value = 0) => new Intl.NumberFormat('en-KE', { style: 'currency', currency: 'KES', maximumFractionDigits: 2 }).format(Number(value) || 0);
  const dateLabel = (value) => value ? new Date(value).toLocaleDateString('en-KE', { day: 'numeric', month: 'short', year: 'numeric' }) : '—';
  // Business-day calculations must use the device's local calendar, not UTC.
  const localDateKey = (date = new Date()) => `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, '0')}-${String(date.getDate()).padStart(2, '0')}`;

  let token = localStorage.getItem('touchin_token') || '';
  let user = (() => { try { return JSON.parse(localStorage.getItem('touchin_user') || 'null'); } catch { localStorage.removeItem('touchin_user'); return null; } })();
  let authMode = 'login';
  let authForm = { email: '', password: '', business_name: '', full_name: '' };
  let authConfirmPassword = '';
  let resetForm = { token: '', password: '', confirmPassword: '' };
  let loading = false;
  let busy = false;
  let error = '';
  let notice = '';
  // The overview is the landing page; checkout remains a focused workspace.
  let view = 'overview';
  let branches = [];
  let products = [];
  let suppliers = [];
  let customers = [];
  let customerForm = { name: '', phone: '', email: '', address: '', tax_number: '', notes: '' };
  let customerSales = [];
  let activeCustomer = null;
  let expenses = [];
  let financialSummary = { revenue: 0, cost_of_goods: 0, gross_profit: 0, refunds: 0, expenses: 0, net_profit: 0, orders: 0, expense_count: 0 };
  let expenseForm = { branch_id: '', category: 'Rent', description: '', amount: '', spent_at: localDateKey() };
  let purchaseOrders = [];
  let stocktakes = [];
  let stocktakeForm = { branch_id: '', notes: 'Physical stock count' };
  let stocktakeCounts = [];
  let supplierForm = { name: '', contact_name: '', email: '', phone: '', tax_number: '', address: '', notes: '' };
  let editingSupplierId = null;
  let purchaseOrderForm = { supplier_id: '', branch_id: '', notes: '' };
  let editingPurchaseOrderId = null;
  let purchaseOrderItems = [{ product_id: '', quantity: 1, unit_cost: '' }];
  let showPurchaseProductForm = false;
  let purchaseProductForm = { sku: '', barcode: '', name: '', category: '', unit_price: '', cost_price: '', reorder_level: 10 };
  let purchaseOrderSearch = '';
  let purchaseOrderStatus = 'all';
  let receivingOrder = null;
  let receiveQuantities = {};
  $: filteredPurchaseOrders = purchaseOrders.filter(order => {
    const q = purchaseOrderSearch.trim().toLowerCase();
    const matchesQuery = !q || [order.order_number, order.supplier_name, order.branch_name].some(value => String(value || '').toLowerCase().includes(q));
    return matchesQuery && (purchaseOrderStatus === 'all' || order.status === purchaseOrderStatus);
  });
  $: purchaseOrderMetrics = {
    open: purchaseOrders.filter(order => ['ordered', 'partially_received'].includes(order.status)).length,
    drafts: purchaseOrders.filter(order => order.status === 'draft').length,
    received: purchaseOrders.filter(order => order.status === 'received').length,
    value: purchaseOrders.filter(order => order.status !== 'cancelled').reduce((sum, order) => sum + Number(order.subtotal || 0), 0)
  };
  let stock = [];
  let sales = [];
  let posHistorySearch = '';
  $: posHistorySales = sales.filter(sale => [sale.id, sale.customer, sale.status].some(value => String(value ?? '').toLowerCase().includes(posHistorySearch.trim().toLowerCase())));
  let receiptLoadingId = null;
  $: posTodaySales = sales.filter(sale => { if (sale.status !== 'completed') return false; const date = new Date(sale.created_at); const now = new Date(); return date.getFullYear() === now.getFullYear() && date.getMonth() === now.getMonth() && date.getDate() === now.getDate(); });
  $: posTodayRevenue = posTodaySales.reduce((sum, sale) => sum + Number(sale.total || 0), 0);
  $: posTodayCash = posTodaySales.reduce((sum, sale) => sum + (sale.payments || []).filter(payment => payment.method === 'cash').reduce((subtotal, payment) => subtotal + Number(payment.amount || 0), 0), 0);
  $: posTodayMpesa = posTodaySales.reduce((sum, sale) => sum + (sale.payments || []).filter(payment => payment.method === 'mpesa').reduce((subtotal, payment) => subtotal + Number(payment.amount || 0), 0), 0);
  $: posTodayExpenses = expenses.filter(expense => !expense.is_void && String(expense.spent_at || expense.created_at || '').slice(0, 10) === localDateKey()).reduce((sum, expense) => sum + Number(expense.amount || 0), 0);
  $: posTodayNetBeforeStockCost = posTodayRevenue - posTodayExpenses;
  let saleReturns = [];
  let returnForm = { sale_id: '', sale_item_id: '', quantity: 1, reason: '', refund_method: 'cash', restock: true };
  $: selectedReturnSale = sales.find(sale => String(sale.id) === String(returnForm.sale_id));
  let summary = { totals: { orders: 0, revenue: 0, profit: 0, avg_order_value: 0 }, series: [] };
  let lowStock = [];
  let topProducts = [];
  let teamMembers = [];
  let auditEvents = [];
  let sessions = [];
  let teamForm = { email: '', role: 'staff' };
  let memberships = [];
  let isPlatformAdmin = false;
  let branchForm = { code: '', name: '', address: '' };
  let productForm = { sku: '', barcode: '', name: '', category: '', unit_price: '', cost_price: '', reorder_level: 10 };
  let stockForm = { branch_id: '', product_id: '', quantity: 1, note: 'Received stock' };
  let stockBatches = [];
  let batchForm = { branch_id: '', product_id: '', batch_number: '', quantity: 1, expiry_date: '', notes: '' };
  let adjustStockForm = { branch_id: '', product_id: '', quantity_change: -1, note: '' };
  let transferForm = { from_branch_id: '', to_branch_id: '', product_id: '', quantity: 1, notes: '' };
  let stockTransfers = [];
  let transferStatusFilter = 'all';
  let transferSearch = '';
  let receivingTransfer = null;
  let transferReceiveQuantity = 1;
  let transferReceiveNotes = '';
  $: filteredStockTransfers = stockTransfers.filter(item => {
    const q = transferSearch.trim().toLowerCase();
    const matches = !q || [item.transfer_number, item.from_branch_name, item.to_branch_name, item.product_name, item.sku].some(value => String(value || '').toLowerCase().includes(q));
    return matches && (transferStatusFilter === 'all' || item.status === transferStatusFilter);
  });
  $: transferAvailableStock = Number(stock.find(item => Number(item.branch_id) === Number(transferForm.from_branch_id) && Number(item.product_id) === Number(transferForm.product_id))?.quantity || 0);
  let saleForm = { branch_id: '', product_id: '', quantity: 1, customer: '' };
  let posBranchId = '';
  let posCustomer = '';
  let posCustomerId = '';
  let posBarcode = '';
  let desktopScannerOpen = false;
  let desktopVideo;
  let desktopScanStream = null;
  let desktopScanTimer = null;
  let desktopBarcodeDetector = null;
  let posSearch = '';
  let posCategory = 'all';
  let cashReceived = '';
  let posCart = [];
  let posPayments = [{ method: 'cash', amount: '', reference: '' }];
  let posShift = null;
  let shiftReport = null;
  let lastClosedShift = null;
  let lastClosedShiftReport = null;
  let shiftFloat = '0';
  let shiftClosing = '';
  $: shiftCashVariance = shiftClosing === '' ? null : Number(shiftClosing) - Number(posShift?.expected_cash || 0);
  let lastReceipt = null;
  let pendingOfflineSales = [];
  $: syncableOfflineSales = pendingOfflineSales.filter(item => Number(item.ownerUserId) === Number(user?.user_id));
  let syncingOffline = false;
  let mpesaPhone = '';
  let billingPlans = [];
  let billingCurrent = null;
  let billingPayments = [];
  let billingPhone = '';
  let billingPlan = 'starter';
  let billingBusy = false;
  let platformAnnouncements = [];
  let supportTickets = [];
  let supportForm = { subject: '', message: '' };
  let supportBusy = false;
  let paymentIntentId = '';
  let providerPaymentStatus = '';
  let cardIntentId = '';
  let cardPaymentStatus = '';
  let posCheckoutKey = '';
  let paymentConfig = { mpesa_available: false, card_available: false };
  $: posTotal = posCart.reduce((sum, line) => sum + Number(line.unit_price) * line.quantity, 0);
  $: cashChange = Math.max(0, Number(cashReceived || 0) - posTotal);
  $: posPaymentsTotal = posPayments.reduce((sum, line) => sum + Number(line.amount || 0), 0) + (posPayments.length === 1 && posPayments[0].amount === '' ? posTotal : 0);
  $: posCashDue = posPayments.filter(line => line.method === 'cash').reduce((sum, line) => sum + Number(line.amount || 0), 0) + (posPayments.length === 1 && posPayments[0].method === 'cash' && posPayments[0].amount === '' ? posTotal : 0);
  $: cashSuggestions = [...new Set([Number(posTotal.toFixed(2)), ...[50, 100, 200, 500, 1000, 2000, 5000].filter(amount => amount >= posTotal)])].slice(0, 5);
  $: posCategories = [...new Set(products.map(product => String(product.category || '').trim()).filter(Boolean))].sort((a, b) => a.localeCompare(b));
  $: posQuickProducts = topProducts.slice(0, 4).map(item => products.find(product => Number(product.id) === Number(item.product_id))).filter(Boolean);
  $: posBranchLowStock = lowStock.filter(item => Number(item.branch_id) === Number(posBranchId));
  $: filteredPosProducts = products.filter(product => {
    const query = posSearch.trim().toLowerCase();
    const matchesQuery = !query || [product.name, product.sku, product.barcode, product.category].some(value => String(value || '').toLowerCase().includes(query));
    const matchesCategory = posCategory === 'all' || String(product.category || '') === posCategory;
    return matchesQuery && matchesCategory;
  });

  const nav = [
    { id: 'overview', label: 'Overview', icon: '◫' },
    { id: 'pos', label: 'Point of Sale', icon: '▣' },
    { id: 'products', label: 'Products', icon: '▦' },
    { id: 'branches', label: 'Branches', icon: '⌂' },
    { id: 'stock', label: 'Stock control', icon: '⇄' },
    { id: 'purchasing', label: 'Purchasing', icon: '▤' },
    { id: 'customers', label: 'Customers', icon: '♙' },
    { id: 'finance', label: 'Finance', icon: '◈' },
    { id: 'stocktakes', label: 'Stocktake', icon: '✓' },
    { id: 'sales', label: 'Sales', icon: '↗' },
    { id: 'team', label: 'Team', icon: '♙' },
    { id: 'billing', label: 'Plans & Billing', icon: '▤' },
    { id: 'platform', label: 'Super Admin', icon: '⚙' },
    { id: 'activity', label: 'Activity log', icon: '◷' },
    { id: 'alerts', label: 'Stock alerts', icon: '⚑' },
    { id: 'sessions', label: 'Sessions', icon: '⌁' },
    { id: 'reports', label: 'Reports', icon: '▥' }
  ];

  async function downloadCSV(resource) {
    error = '';
    try {
      const response = await fetch(`${API_BASE}/exports/${resource}.csv`, { headers: token ? { Authorization: `Bearer ${token}` } : {} });
      if (!response.ok) {
        const payload = await response.json().catch(() => ({}));
        throw new Error(payload.error || `Export failed (${response.status})`);
      }
      const blob = await response.blob();
      const url = URL.createObjectURL(blob);
      const link = document.createElement('a');
      link.href = url; link.download = `inventra-${resource}.csv`;
      document.body.appendChild(link); link.click(); link.remove();
      URL.revokeObjectURL(url);
      notice = `${resource} CSV export is ready.`;
    } catch (err) { error = err.message; }
  }

  async function api(path, options = {}) {
    const headers = { ...(options.body ? { 'Content-Type': 'application/json' } : {}), ...(token ? { Authorization: `Bearer ${token}` } : {}), ...options.headers };
    const controller = new AbortController();
    const timeout = window.setTimeout(() => controller.abort(), 20000);
    try {
      const response = await fetch(`${API_BASE}${path}`, { ...options, headers, signal: options.signal || controller.signal });
      if (response.status === 204) return null;
      const payload = await response.json().catch(() => ({}));
      if (!response.ok) throw new Error(payload.error || `Request failed (${response.status})`);
      return payload;
    } catch (err) {
      if (err?.name === 'AbortError') throw new Error('The request took too long. Check your connection and try again.');
      if (!navigator.onLine) throw new Error('You are offline. Check your internet connection and retry.');
      throw err;
    } finally { window.clearTimeout(timeout); }
  }

  async function loadBilling() {
    try {
      const [plans, current, payments, announcements, tickets] = await Promise.all([api('/billing/plans'), api('/billing/subscription'), api('/billing/subscription/payments'), api('/announcements'), api('/support/tickets')]);
      billingPlans = plans || []; billingCurrent = current; billingPayments = payments || []; platformAnnouncements = announcements || []; supportTickets = tickets || [];
      if (!billingPlans.some(plan => plan.slug === billingPlan && plan.monthly_price_kes > 0)) billingPlan = billingPlans.find(plan => plan.monthly_price_kes > 0)?.slug || 'starter';
    } catch (err) { error = err.message || 'Could not load subscription details.'; }
  }
  async function submitSupportTicket(event) {
    event.preventDefault(); supportBusy = true; error = ''; notice = '';
    try { await api('/support/tickets', { method: 'POST', body: JSON.stringify(supportForm) }); supportForm = { subject: '', message: '' }; supportTickets = await api('/support/tickets'); notice = 'Your support request has been submitted.'; }
    catch (err) { error = err.message || 'Could not submit support request.'; }
    finally { supportBusy = false; }
  }

  async function startSubscriptionPayment(event) {
    event.preventDefault();
    if (!billingPhone.trim()) { error = 'Enter the M-Pesa phone number to receive the payment prompt.'; return; }
    billingBusy = true; error = ''; notice = '';
    try {
      const result = await api('/billing/subscription/mpesa', { method: 'POST', body: JSON.stringify({ plan: billingPlan, phone: billingPhone }) });
      notice = result.message || 'M-Pesa prompt sent. Complete payment on your phone.'; await loadBilling();
    } catch (err) { error = err.message || 'Could not start subscription payment.'; }
    finally { billingBusy = false; }
  }

  async function loadPaymentConfig() {
    try {
      paymentConfig = await api('/payments/config');
    } catch {
      paymentConfig = { mpesa_available: false, card_available: false };
    }
  }

  async function loadPlatformAccess() {
    try { await api('/platform/me'); isPlatformAdmin = true; }
    catch { isPlatformAdmin = false; if (view === 'platform') view = 'overview'; }
  }

  async function loadMemberships() {
    try { memberships = await api('/auth/memberships') || []; }
    catch (err) { error = err.message; }
  }

  async function switchWorkspace(event) {
    const tenantId = Number(event.currentTarget.value);
    if (!tenantId || tenantId === user?.tenant_id) return;
    busy = true; error = ''; notice = '';
    try {
      const result = await api('/auth/switch', { method: 'POST', body: JSON.stringify({ tenant_id: tenantId }) });
      token = result.token; user = result.user;
      localStorage.setItem('touchin_token', token);
      localStorage.setItem('touchin_user', JSON.stringify(user));
      await loadPlatformAccess();
      view = 'overview';
      posCart = []; posShift = null; lastReceipt = null;
      activeCustomer = null; customerSales = []; customers = [];
      returnForm = { sale_id: '', sale_item_id: '', quantity: 1, reason: '', refund_method: 'cash', restock: true }; saleReturns = [];
      suppliers = []; purchaseOrders = []; stocktakes = []; expenses = []; stockTransfers = []; receivingTransfer = null;
      notice = `Switched to ${result.business_name}.`;
      await loadMemberships();
      await refreshData();
      await loadStockTransfers();
      await loadStockBatches();
      await loadCurrentShift();
    } catch (err) { error = err.message; await loadMemberships(); }
    finally { busy = false; }
  }

  async function loadTeam() {
    if (user?.role !== 'owner') return;
    teamMembers = await api('/team/members');
  }

  async function loadAudit() {
    if (!['owner', 'manager'].includes(user?.role)) return;
    auditEvents = await api('/audit?limit=100');
  }

  async function loadSessions() {
    sessions = await api('/auth/sessions') || [];
  }

  async function revokeSession(sessionId) {
    if (!confirm('Sign out this session? That device will need to log in again.')) return;
    busy = true; error = ''; notice = '';
    try {
      await api(`/auth/sessions/${sessionId}`, { method: 'DELETE' });
      notice = 'Session revoked successfully.';
      await loadSessions();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function addTeamMember(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      await api('/team/members', { method: 'POST', body: JSON.stringify(teamForm) });
      teamForm = { email: '', role: 'staff' };
      notice = 'Team member added to this business.';
      await loadTeam();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function updateTeamRole(userId, role) {
    busy = true; error = ''; notice = '';
    try {
      await api(`/team/members/${userId}`, { method: 'PATCH', body: JSON.stringify({ role }) });
      notice = 'Team member role updated.';
      await loadTeam();
    } catch (err) { error = err.message; await loadTeam(); }
    finally { busy = false; }
  }

  async function removeTeamMember(userId) {
    if (!confirm('Remove this person from your business? Their access to this business will end.')) return;
    busy = true; error = ''; notice = '';
    try {
      await api(`/team/members/${userId}`, { method: 'DELETE' });
      notice = 'Team member removed.';
      await loadTeam();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function refreshData() {
    loading = true;
    error = '';
    try {
      const [branchRows, productRows, stockRows, saleRows, salesSummary, lowRows, topRows, customerRows] = await Promise.all([
        api('/branches'), api('/products?limit=500'), api('/stock?limit=500'),
        api('/sales?limit=100'), api('/reports/sales-summary?group_by=day'),
        api('/reports/low-stock'), api('/reports/top-products?by=revenue&limit=5'),
        api('/customers?limit=100')
      ]);
      branches = branchRows || [];
      products = productRows || [];
      stock = stockRows || [];
      sales = saleRows || [];
      summary = salesSummary || summary;
      lowStock = lowRows || [];
      topProducts = topRows || [];
      customers = customerRows || [];
      if (!stockForm.branch_id && branches.length) stockForm.branch_id = String(branches[0].id);
      if (!stockForm.product_id && products.length) stockForm.product_id = String(products[0].id);
      if (!transferForm.from_branch_id && branches.length) transferForm.from_branch_id = String(branches[0].id);
      if (!transferForm.to_branch_id && branches.length > 1) transferForm.to_branch_id = String(branches[1].id);
      if (!transferForm.product_id && products.length) transferForm.product_id = String(products[0].id);
      if (!saleForm.branch_id && branches.length) saleForm.branch_id = String(branches[0].id);
      if (!posBranchId && branches.length) posBranchId = String(branches[0].id);
      if (!saleForm.product_id && products.length) saleForm.product_id = String(products[0].id);
      const cachedSnapshot = await loadSnapshot(user?.tenant_id).catch(() => null);
      await saveSnapshot(user?.tenant_id, { ...cachedSnapshot, branches, products, stock, sales, summary, lowStock, topProducts, customers });
    } catch (err) {
      if (/session|token|unauthorized/i.test(err.message)) {
        error = err.message; logout(false);
      } else {
        const snapshot = await loadSnapshot(user?.tenant_id).catch(() => null);
        if (snapshot) {
          branches = snapshot.branches || []; products = snapshot.products || []; stock = snapshot.stock || [];
          sales = snapshot.sales || []; summary = snapshot.summary || summary; lowStock = snapshot.lowStock || [];
          topProducts = snapshot.topProducts || []; customers = snapshot.customers || [];
          notice = 'Offline mode: showing the last saved catalogue and stock snapshot. New checkouts will wait for reconnection.';
          error = '';
          if (!posBranchId && branches.length) posBranchId = String(branches[0].id);
        } else { error = err.message; }
      }
    } finally {
      loading = false;
    }
  }

  function beginPasswordReset() {
    authMode = 'reset-request'; authForm.password = ''; error = ''; notice = '';
  }
  async function requestPasswordReset(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      const result = await api('/auth/password-reset/request', { method: 'POST', body: JSON.stringify({ email: authForm.email.trim().toLowerCase() }) });
      notice = result.message || 'If an account exists for that email, a reset link will be sent shortly.';
    } catch (err) { error = err.message; } finally { busy = false; }
  }
  async function confirmPasswordReset(event) {
    event.preventDefault(); error = ''; notice = '';
    if (resetForm.password.length < 10 || resetForm.password.length > 128) { error = 'Use a password between 10 and 128 characters.'; return; }
    if (resetForm.password !== resetForm.confirmPassword) { error = 'Your passwords do not match.'; return; }
    busy = true;
    try {
      const result = await api('/auth/password-reset/confirm', { method: 'POST', body: JSON.stringify({ token: resetForm.token, password: resetForm.password }) });
      authMode = 'login'; authForm.password = ''; resetForm = { token: '', password: '', confirmPassword: '' };
      const cleanURL = new URL(window.location.href); cleanURL.hash = ''; window.history.replaceState({}, '', cleanURL.toString());
      notice = result.message || 'Password updated. Sign in again with your new password.';
    } catch (err) { error = err.message; } finally { busy = false; }
  }

  async function submitAuth(event) {
    event.preventDefault();
    error = '';
    const email = authForm.email.trim().toLowerCase();
    if (authMode === 'register') {
      if (!authForm.business_name.trim() || !authForm.full_name.trim()) { error = 'Enter your business name and full name.'; return; }
      if (authForm.password.length < 10 || authForm.password.length > 128) { error = 'Use a password between 10 and 128 characters.'; return; }
      if (authForm.password !== authConfirmPassword) { error = 'Your passwords do not match.'; return; }
    }
    busy = true;
    try {
      const path = authMode === 'register' ? '/auth/register' : '/auth/login';
      const credentials = authMode === 'register'
        ? { business_name: authForm.business_name.trim(), full_name: authForm.full_name.trim(), email, password: authForm.password }
        : { email, password: authForm.password };
      const payload = await api(path, { method: 'POST', body: JSON.stringify(credentials) });
      token = payload.token;
      user = payload.user;
      localStorage.setItem('touchin_token', token);
      localStorage.setItem('touchin_user', JSON.stringify(user));
      authForm.password = '';
      authConfirmPassword = '';
      view = 'overview';
      await loadPlatformAccess();
      notice = authMode === 'register' ? 'Your Business Dashboard is ready.' : 'Welcome back.';
      await loadMemberships();
      await loadPaymentConfig();
      await refreshData();
      await loadStockTransfers();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function logout() {
    const oldToken = token;
    const controller = new AbortController();
    const timeout = window.setTimeout(() => controller.abort(), 5000);
    try {
      if (oldToken) await fetch(`${API_BASE}/auth/logout`, { method: 'POST', headers: { Authorization: `Bearer ${oldToken}` }, keepalive: true, signal: controller.signal });
    } catch {
      // Clear the local session even if the server cannot be reached; its token will expire naturally.
    } finally {
      token = ''; user = null; isPlatformAdmin = false; view = 'overview';
      localStorage.removeItem('touchin_token'); localStorage.removeItem('touchin_user');
      branches = []; products = []; stock = []; sales = []; customers = [];
      suppliers = []; purchaseOrders = []; stocktakes = []; expenses = []; stockTransfers = []; receivingTransfer = null;
      activeCustomer = null; customerSales = []; memberships = [];
      posCart = []; posShift = null; lastReceipt = null; pendingOfflineSales = [];
      returnForm = { sale_id: '', sale_item_id: '', quantity: 1, reason: '', refund_method: 'cash', restock: true }; saleReturns = [];
      window.clearTimeout(timeout);
    }
  }

  async function createBranch(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      await api('/branches', { method: 'POST', body: JSON.stringify(branchForm) });
      branchForm = { code: '', name: '', address: '' };
      notice = 'Branch added successfully.'; await refreshData();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function createProduct(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      await api('/products', { method: 'POST', body: JSON.stringify({
        ...productForm, unit_price: Number(productForm.unit_price), cost_price: Number(productForm.cost_price),
        reorder_level: Number(productForm.reorder_level)
      }) });
      productForm = { sku: '', barcode: '', name: '', category: '', unit_price: '', cost_price: '', reorder_level: 10 };
      notice = 'Product added successfully.'; await refreshData();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function receiveStock(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      await api('/stock/receive', { method: 'POST', body: JSON.stringify({
        branch_id: Number(stockForm.branch_id), product_id: Number(stockForm.product_id),
        quantity: Number(stockForm.quantity), note: stockForm.note
      }) });
      notice = 'Stock received and ledger updated.'; await refreshData();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function loadPurchasing() {
    try {
      const [supplierRows, orderRows] = await Promise.all([api('/suppliers?active_only=false'), api('/purchase-orders?limit=100')]);
      suppliers = supplierRows || [];
      purchaseOrders = orderRows || [];
      if (!purchaseOrderForm.supplier_id && suppliers.some(item => item.is_active)) purchaseOrderForm.supplier_id = String(suppliers.find(item => item.is_active).id);
      if (!purchaseOrderForm.branch_id && branches.length) purchaseOrderForm.branch_id = String(branches[0].id);
      if (purchaseOrderItems.length === 1 && !purchaseOrderItems[0].product_id && products.length) purchaseOrderItems[0].product_id = String(products[0].id);
    } catch (err) { error = err.message; }
  }

  function resetSupplierForm() {
    editingSupplierId = null;
    supplierForm = { name: '', contact_name: '', email: '', phone: '', tax_number: '', address: '', notes: '' };
  }

  function editSupplier(supplier) {
    editingSupplierId = supplier.id;
    supplierForm = {
      name: supplier.name || '',
      contact_name: supplier.contact_name || '',
      email: supplier.email || '',
      phone: supplier.phone || '',
      tax_number: supplier.tax_number || '',
      address: supplier.address || '',
      notes: supplier.notes || ''
    };
    error = '';
    notice = '';
  }

  async function createSupplier(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      if (editingSupplierId) {
        await api(`/suppliers/${editingSupplierId}`, { method: 'PATCH', body: JSON.stringify(supplierForm) });
        notice = 'Supplier details updated.';
      } else {
        await api('/suppliers', { method: 'POST', body: JSON.stringify(supplierForm) });
        notice = 'Supplier saved successfully.';
      }
      resetSupplierForm();
      await loadPurchasing();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function toggleSupplierStatus(supplier) {
    const nextActive = !supplier.is_active;
    if (!confirm(`${nextActive ? 'Reactivate' : 'Deactivate'} ${supplier.name}?`)) return;
    busy = true; error = ''; notice = '';
    try {
      await api(`/suppliers/${supplier.id}`, { method: 'PATCH', body: JSON.stringify({ is_active: nextActive }) });
      notice = nextActive ? 'Supplier reactivated.' : 'Supplier deactivated. Existing purchase orders are preserved.';
      await loadPurchasing();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  function editDraftPurchaseOrder(order) {
    editingPurchaseOrderId = order.id;
    purchaseOrderForm = {
      supplier_id: String(order.supplier_id),
      branch_id: String(order.branch_id),
      notes: order.notes || ''
    };
    purchaseOrderItems = order.items.map(item => ({
      product_id: String(item.product_id),
      quantity: Number(item.quantity_ordered),
      unit_cost: String(item.unit_cost)
    }));
    receivingOrder = null;
    error = '';
    notice = `Editing draft ${order.order_number}. Changes are saved only while it remains a draft.`;
  }

  function resetPurchaseOrderForm() {
    editingPurchaseOrderId = null;
    purchaseOrderForm = { supplier_id: suppliers.find(item => item.is_active)?.id ? String(suppliers.find(item => item.is_active).id) : '', branch_id: branches[0]?.id ? String(branches[0].id) : '', notes: '' };
    purchaseOrderItems = [{ product_id: products[0]?.id ? String(products[0].id) : '', quantity: 1, unit_cost: '' }];
  }

  async function createPurchaseOrder(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      const isEditing = Boolean(editingPurchaseOrderId);
      const payload = {
        supplier_id: Number(purchaseOrderForm.supplier_id), branch_id: Number(purchaseOrderForm.branch_id),
        notes: purchaseOrderForm.notes.trim() || undefined,
        items: purchaseOrderItems.map(line => ({ product_id: Number(line.product_id), quantity: Number(line.quantity), unit_cost: Number(line.unit_cost) }))
      };
      const order = await api(isEditing ? `/purchase-orders/${editingPurchaseOrderId}` : '/purchase-orders', {
        method: isEditing ? 'PATCH' : 'POST', body: JSON.stringify(payload)
      });
      notice = isEditing ? `Draft ${order.order_number} updated successfully.` : `Purchase order ${order.order_number} created as a draft.`;
      resetPurchaseOrderForm();
      await loadPurchasing();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function createPurchaseProduct() {
    error = ''; notice = '';
    const sku = purchaseProductForm.sku.trim();
    const name = purchaseProductForm.name.trim();
    if (!sku || !name) { error = 'Enter both a product name and SKU.'; return; }
    if (purchaseProductForm.unit_price === '' || purchaseProductForm.cost_price === '') {
      error = 'Enter the selling price and purchase cost for this product.';
      return;
    }
    busy = true;
    try {
      await api('/products', { method: 'POST', body: JSON.stringify({
        ...purchaseProductForm,
        sku,
        name,
        category: purchaseProductForm.category.trim(),
        unit_price: Number(purchaseProductForm.unit_price),
        cost_price: Number(purchaseProductForm.cost_price),
        reorder_level: Number(purchaseProductForm.reorder_level)
      }) });
      await refreshData();
      const createdProduct = products.find(product =>
        String(product.sku).toLowerCase() === sku.toLowerCase() &&
        String(product.name).toLowerCase() === name.toLowerCase()
      );
      if (!createdProduct) throw new Error('Product was saved, but it could not be loaded into this order. Refresh products and try again.');
      purchaseOrderItems = [
        ...purchaseOrderItems.filter(line => line.product_id),
        { product_id: String(createdProduct.id), quantity: 1, unit_cost: String(purchaseProductForm.cost_price) }
      ];
      purchaseProductForm = { sku: '', barcode: '', name: '', category: '', unit_price: '', cost_price: '', reorder_level: 10 };
      showPurchaseProductForm = false;
      notice = createdProduct.name + ' was added to the catalogue and this purchase order.';
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function submitPurchaseOrder(id) {
    busy = true; error = ''; notice = '';
    try { await api(`/purchase-orders/${id}/submit`, { method: 'POST' }); notice = 'Purchase order submitted to supplier.'; await loadPurchasing(); }
    catch (err) { error = err.message; }
    finally { busy = false; }
  }

  function addPurchaseOrderLine(count = 1) {
    const remaining = 200 - purchaseOrderItems.length;
    const addCount = Math.min(Math.max(1, Number(count) || 1), remaining);
    if (addCount <= 0) { error = 'A purchase order can contain up to 200 product lines.'; return; }
    const newLines = Array.from({ length: addCount }, () => ({
      product_id: '', quantity: 1, unit_cost: ''
    }));
    purchaseOrderItems = [...purchaseOrderItems, ...newLines];
    error = '';
    notice = addCount === 1 ? 'Product line added.' : `${addCount} product lines added.`;
  }

  function removePurchaseOrderLine(index) {
    if (purchaseOrderItems.length > 1) purchaseOrderItems = purchaseOrderItems.filter((_, i) => i !== index);
  }

  function beginReceivePurchaseOrder(order) {
    receivingOrder = order;
    receiveQuantities = Object.fromEntries(order.items.map(item => [item.id, 0]));
  }

  async function receivePurchaseOrder() {
    if (!receivingOrder) return;
    const lines = receivingOrder.items.map(item => ({ item_id: item.id, quantity: Number(receiveQuantities[item.id] || 0), outstanding: item.quantity_ordered - item.quantity_received })).filter(line => line.quantity > 0).map(({ item_id, quantity }) => ({ item_id, quantity }));
    if (!lines.length) { error = 'Enter at least one quantity to receive.'; return; }
    busy = true; error = ''; notice = '';
    try {
      const updated = await api('/purchase-orders/' + receivingOrder.id + '/receive', { method: 'POST', body: JSON.stringify({ reference: receivingOrder.order_number, note: 'Goods received against purchase order', items: lines }) });
      notice = 'Delivery recorded. ' + updated.order_number + ' is now ' + updated.status.replace('_', ' ') + '.';
      receivingOrder = null; receiveQuantities = {};
      await loadPurchasing(); await refreshData();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function cancelPurchaseOrder(id) {
    if (!confirm('Cancel this purchase order?')) return;
    busy = true; error = ''; notice = '';
    try { await api(`/purchase-orders/${id}/cancel`, { method: 'POST' }); notice = 'Purchase order cancelled.'; await loadPurchasing(); }
    catch (err) { error = err.message; }
    finally { busy = false; }
  }

  function prepareStocktakeCounts() {
    const branchId = Number(stocktakeForm.branch_id);
    stocktakeCounts = products.map(product => {
      const balance = stock.find(row => Number(row.branch_id) === branchId && Number(row.product_id) === Number(product.id));
      return { product_id: product.id, name: product.name, sku: product.sku, expected: Number(balance?.quantity || 0), counted_quantity: Number(balance?.quantity || 0) };
    });
  }

  async function loadStocktakes() {
    try {
      stocktakes = await api('/stocktakes?limit=100') || [];
      if (!stocktakeForm.branch_id && branches.length) stocktakeForm.branch_id = String(branches[0].id);
      prepareStocktakeCounts();
    } catch (err) { error = err.message; }
  }

  async function createStocktake(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      const result = await api('/stocktakes', { method: 'POST', body: JSON.stringify({
        branch_id: Number(stocktakeForm.branch_id), notes: stocktakeForm.notes,
        items: stocktakeCounts.map(line => ({ product_id: Number(line.product_id), counted_quantity: Number(line.counted_quantity) }))
      }) });
      notice = `Stocktake ${result.count_number} saved as a draft. Review it, then apply the count to update inventory.`;
      await loadStocktakes();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function applyStocktake(id) {
    if (!confirm('Apply this physical count? Inventory quantities will be adjusted and the stock ledger updated.')) return;
    busy = true; error = ''; notice = '';
    try {
      const result = await api(`/stocktakes/${id}/apply`, { method: 'POST' });
      notice = `Stocktake ${result.count_number} applied. Inventory has been reconciled.`;
      await loadStocktakes(); await refreshData();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function cancelStocktake(id) {
    if (!confirm('Cancel this draft stocktake?')) return;
    busy = true; error = ''; notice = '';
    try { await api(`/stocktakes/${id}/cancel`, { method: 'POST' }); notice = 'Stocktake cancelled.'; await loadStocktakes(); }
    catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function loadFinance() {
    try {
      const [expenseRows, summaryRow] = await Promise.all([api('/expenses?limit=100'), api('/reports/financial-summary')]);
      expenses = expenseRows || [];
      financialSummary = summaryRow || financialSummary;
      if (!expenseForm.branch_id && branches.length) expenseForm.branch_id = String(branches[0].id);
    } catch (err) { error = err.message; }
  }

  async function createExpense(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      await api('/expenses', { method: 'POST', body: JSON.stringify({
        branch_id: expenseForm.branch_id ? Number(expenseForm.branch_id) : null,
        category: expenseForm.category, description: expenseForm.description,
        amount: Number(expenseForm.amount), spent_at: expenseForm.spent_at
      }) });
      expenseForm = { ...expenseForm, description: '', amount: '' };
      notice = 'Expense recorded in the business ledger.';
      await loadFinance();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function voidExpense(id) {
    if (!confirm('Void this expense? It will remain in history but will no longer affect net profit.')) return;
    busy = true; error = ''; notice = '';
    try { await api(`/expenses/${id}/void`, { method: 'POST' }); notice = 'Expense voided.'; await loadFinance(); }
    catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function createCustomer(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      await api('/customers', { method: 'POST', body: JSON.stringify(customerForm) });
      customerForm = { name: '', phone: '', email: '', address: '', tax_number: '', notes: '' };
      notice = 'Customer profile created.';
      await refreshData();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function loadCustomerSales(customer) {
    activeCustomer = customer; customerSales = []; error = '';
    try { customerSales = await api(`/customers/${customer.id}/sales?limit=100`) || []; }
    catch (err) { error = err.message; }
  }

  async function adjustStock(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      await api('/stock/adjust', { method: 'POST', body: JSON.stringify({
        branch_id: Number(adjustStockForm.branch_id), product_id: Number(adjustStockForm.product_id),
        quantity_change: Number(adjustStockForm.quantity_change), note: adjustStockForm.note
      }) });
      notice = 'Stock adjustment recorded in the movement ledger.';
      adjustStockForm = { ...adjustStockForm, quantity_change: -1, note: '' };
      await refreshData();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function loadStockBatches() {
    try { stockBatches = await api('/stock/batches?limit=500') || []; }
    catch (err) { error = err.message; }
  }

  async function receiveStockBatch(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      await api('/stock/batches', { method: 'POST', body: JSON.stringify({
        branch_id: Number(batchForm.branch_id), product_id: Number(batchForm.product_id),
        batch_number: batchForm.batch_number.trim(), quantity: Number(batchForm.quantity),
        expiry_date: batchForm.expiry_date || undefined, notes: batchForm.notes.trim() || undefined
      }) });
      notice = 'Batch received. Inventory balance and movement ledger updated.';
      batchForm = { ...batchForm, batch_number: '', quantity: 1, expiry_date: '', notes: '' };
      await Promise.all([loadStockBatches(), refreshData()]);
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function loadStockTransfers() {
    try { stockTransfers = await api('/stock/transfers?limit=200') || []; }
    catch (err) { error = err.message; }
  }

  async function createStockTransfer(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      const transfer = await api('/stock/transfers', { method: 'POST', body: JSON.stringify({
        from_branch_id: Number(transferForm.from_branch_id), to_branch_id: Number(transferForm.to_branch_id),
        product_id: Number(transferForm.product_id), quantity: Number(transferForm.quantity), notes: transferForm.notes
      }) });
      notice = 'Transfer request ' + transfer.transfer_number + ' created. Source stock has not moved yet.';
      transferForm = { ...transferForm, quantity: 1, notes: '' };
      await loadStockTransfers();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function stockTransferAction(id, action) {
    const prompts = { approve: 'Approve this stock transfer request?', reject: 'Reject this transfer request?', cancel: 'Cancel this transfer request?', dispatch: 'Dispatch the requested quantity? Source stock will be deducted now.' };
    if (prompts[action] && !confirm(prompts[action])) return;
    busy = true; error = ''; notice = '';
    try {
      const updated = await api('/stock/transfers/' + id + '/' + action, { method: 'POST' });
      notice = 'Transfer ' + updated.transfer_number + ' updated: ' + updated.status.replace('_', ' ') + '.';
      await loadStockTransfers();
      if (action === 'dispatch') await refreshData();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  function beginReceiveStockTransfer(item) {
    receivingTransfer = item;
    transferReceiveQuantity = Math.max(1, item.quantity_dispatched - item.quantity_received);
    transferReceiveNotes = '';
  }

  async function receiveStockTransfer(event) {
    event.preventDefault();
    if (!receivingTransfer) return;
    busy = true; error = ''; notice = '';
    try {
      const updated = await api('/stock/transfers/' + receivingTransfer.id + '/receive', { method: 'POST', body: JSON.stringify({
        quantity: Number(transferReceiveQuantity), notes: transferReceiveNotes
      }) });
      notice = 'Delivery recorded for ' + updated.transfer_number + '. ' + updated.quantity_received + ' of ' + updated.quantity_dispatched + ' units received.';
      receivingTransfer = null; transferReceiveNotes = '';
      await loadStockTransfers(); await refreshData();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function createSale(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      await api('/sales', { method: 'POST', body: JSON.stringify({
        branch_id: Number(saleForm.branch_id), customer: saleForm.customer || null,
        customer_id: saleForm.customer_id ? Number(saleForm.customer_id) : null,
        items: [{ product_id: Number(saleForm.product_id), quantity: Number(saleForm.quantity) }]
      }) });
      saleForm = { ...saleForm, quantity: 1, customer: '' };
      notice = 'Sale recorded successfully.'; await refreshData();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function refreshOfflineQueue() {
    try { pendingOfflineSales = (await queuedSales()).filter(item => Number(item.tenantId) === Number(user?.tenant_id)); }
    catch (err) { error = 'Offline queue is unavailable in this browser.'; }
  }

  async function syncOfflineSales() {
    if (!token || !navigator.onLine || syncingOffline) return;
    syncingOffline = true;
    try {
      await refreshOfflineQueue();
      for (const item of [...pendingOfflineSales]) {
        if (Number(item.tenantId) !== Number(user?.tenant_id) || Number(item.ownerUserId) !== Number(user?.user_id)) continue;
        try {
          // Persist the attempt before sending. If the tab closes mid-request,
          // the same idempotency key is reused on the next launch.
          await updateQueuedSale(item.key, {
            status: 'syncing',
            attempts: Number(item.attempts || 0) + 1,
            lastAttemptAt: new Date().toISOString(),
            lastError: ''
          });
          await api('/sales', {
            method: 'POST',
            headers: { 'Idempotency-Key': item.key },
            body: JSON.stringify(item.payload)
          });
          await removeQueuedSale(item.key);
        } catch (err) {
          // Keep rejected orders durable and explain what needs cashier attention.
          await updateQueuedSale(item.key, {
            status: 'needs_attention',
            lastError: err.message,
            lastAttemptAt: new Date().toISOString()
          }).catch(() => {});
          error = `Offline sale from ${new Date(item.createdAt).toLocaleString()} is still pending (attempt ${Number(item.attempts || 0) + 1}): ${err.message}`;
          break;
        }
      }
      await refreshOfflineQueue();
      if (!pendingOfflineSales.some(item => Number(item.ownerUserId) === Number(user?.user_id))) {
        await refreshData();
        await loadCurrentShift();
      }
    } finally { syncingOffline = false; }
  }

  async function loadCurrentShift() {
    try {
      const result = await api('/pos/shifts/current');
      posShift = result?.shift || null;
      shiftReport = posShift ? await api(`/pos/shifts/${posShift.id}/report`) : null;
      const cachedSnapshot = await loadSnapshot(user?.tenant_id).catch(() => null);
      await saveSnapshot(user?.tenant_id, { ...cachedSnapshot, posShift });
    } catch (err) {
      const cachedSnapshot = await loadSnapshot(user?.tenant_id).catch(() => null);
      posShift = cachedSnapshot?.posShift || null;
      shiftReport = null;
    }
  }

  async function startCashierShift(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      const result = await api('/pos/shifts', { method: 'POST', body: JSON.stringify({ branch_id: Number(posBranchId), opening_float: Number(shiftFloat || 0) }) });
      posShift = result; lastClosedShift = null; lastClosedShiftReport = null; await loadCurrentShift(); notice = 'Cashier shift opened. You can now start checking out customers.';
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function endCashierShift(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      const result = await api(`/pos/shifts/${posShift.id}/close`, { method: 'POST', body: JSON.stringify({ closing_count: Number(shiftClosing) }) });
      lastClosedShift = result; lastClosedShiftReport = await api(`/pos/shifts/${result.id}/report`); posShift = null; shiftReport = null; shiftClosing = ''; notice = `Shift closed. Expected cash: ${money(result.expected_cash)}. Difference: ${money(result.cash_difference || 0)}.`; await refreshData();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  function availableFor(productId) {
    const balance = stock.find(row => Number(row.product_id) === Number(productId) && Number(row.branch_id) === Number(posBranchId));
    return Number(balance?.quantity || 0);
  }

  function addToCart(product) {
    if (!posBranchId) { error = 'Choose a branch before adding products.'; return; }
    const available = availableFor(product.id);
    const existing = posCart.find(line => line.product_id === product.id);
    if ((existing?.quantity || 0) + 1 > available) { error = `Only ${available} units of ${product.name} are available at this branch.`; return; }
    error = '';
    if (existing) posCart = posCart.map(line => line.product_id === product.id ? { ...line, quantity: line.quantity + 1 } : line);
    else posCart = [...posCart, { product_id: product.id, name: product.name, sku: product.sku, unit_price: product.unit_price, quantity: 1 }];
  }

  function updateCartQuantity(productId, quantity) {
    const next = Number(quantity);
    if (!Number.isInteger(next) || next < 1) { posCart = posCart.filter(line => line.product_id !== productId); if (!posCart.length) cashReceived = ''; return; }
    const line = posCart.find(item => item.product_id === productId);
    if (next > availableFor(productId)) { error = `Only ${availableFor(productId)} units are available.`; return; }
    error = '';
    posCart = posCart.map(item => item.product_id === productId ? { ...item, quantity: next } : item);
  }

  function addBarcodeValue(rawValue) {
    const value = String(rawValue || '').trim().toLowerCase();
    if (!value) return;
    const product = products.find(item => [item.sku, item.barcode].some(code => String(code || '').trim().toLowerCase() === value));
    if (!product) { error = `No product matches “${rawValue}”. Check that the barcode is saved on the product, or enter its SKU manually.`; return; }
    addToCart(product);
    if (!error) notice = `${product.name} added to the cart.`;
    posBarcode = '';
  }

  function addBarcodeProduct(event) {
    event.preventDefault();
    addBarcodeValue(posBarcode);
  }

  function stopDesktopBarcodeScanner() {
    if (desktopScanTimer) window.clearTimeout(desktopScanTimer);
    desktopScanTimer = null;
    if (desktopScanStream) desktopScanStream.getTracks().forEach(track => track.stop());
    desktopScanStream = null;
    if (desktopVideo) desktopVideo.srcObject = null;
    desktopScannerOpen = false;
    desktopBarcodeDetector = null;
  }

  async function scanDesktopBarcodeFrame() {
    if (!desktopScannerOpen || !desktopVideo || !desktopBarcodeDetector) return;
    try {
      if (desktopVideo.readyState >= HTMLMediaElement.HAVE_CURRENT_DATA) {
        const codes = await desktopBarcodeDetector.detect(desktopVideo);
        const scanned = codes.find(item => item.rawValue);
        if (scanned?.rawValue) {
          const value = scanned.rawValue;
          stopDesktopBarcodeScanner();
          posBarcode = value;
          addBarcodeValue(value);
          return;
        }
      }
    } catch (err) {
      error = 'Unable to read this barcode. Adjust the camera and try again.';
    }
    if (desktopScannerOpen) desktopScanTimer = window.setTimeout(scanDesktopBarcodeFrame, 180);
  }

  async function startDesktopBarcodeScanner() {
    error = ''; notice = '';
    if (!navigator.mediaDevices?.getUserMedia) {
      error = 'Camera access requires HTTPS and a supported desktop browser. Use the barcode input as an alternative.';
      return;
    }
    if (!('BarcodeDetector' in window)) {
      error = 'This browser does not support built-in barcode detection. Use the latest Chrome or Edge, or enter the barcode manually.';
      return;
    }
    try {
      const formats = await window.BarcodeDetector.getSupportedFormats();
      const wanted = ['aztec', 'code_128', 'code_39', 'ean_13', 'ean_8', 'itf', 'pdf417', 'qr_code', 'upc_a', 'upc_e'];
      const supportedFormats = wanted.filter(format => formats.includes(format));
      if (!supportedFormats.length) {
        error = 'This browser cannot read the supported barcode formats. Enter the barcode manually.';
        return;
      }
      desktopBarcodeDetector = new window.BarcodeDetector({ formats: supportedFormats });
      desktopScanStream = await navigator.mediaDevices.getUserMedia({
        audio: false,
        video: { facingMode: 'environment', width: { ideal: 1280 }, height: { ideal: 720 } }
      });
      desktopScannerOpen = true;
      await tick();
      if (!desktopVideo) throw new Error('Camera preview could not be opened.');
      desktopVideo.srcObject = desktopScanStream;
      await desktopVideo.play();
      scanDesktopBarcodeFrame();
    } catch (err) {
      stopDesktopBarcodeScanner();
      error = err?.name === 'NotAllowedError'
        ? 'Camera permission was denied. Allow camera access in your browser settings and try again.'
        : err?.message || 'Unable to open the desktop camera. Check camera permissions and try again.';
    }
  }

  async function scanProductBarcode() {
    if (!posShift || busy) return;
    if (!Capacitor.isNativePlatform()) {
      await startDesktopBarcodeScanner();
      return;
    }
    busy = true; error = ''; notice = '';
    try {
      const support = await BarcodeScanner.isSupported();
      if (!support.supported) {
        error = 'This device does not support barcode scanning. Enter the product SKU manually.';
        return;
      }
      if (Capacitor.getPlatform() === 'android') {
        const module = await BarcodeScanner.isGoogleBarcodeScannerModuleAvailable();
        if (!module.available) {
          await BarcodeScanner.installGoogleBarcodeScannerModule();
          notice = 'The Google barcode scanner component is being installed. Tap Scan barcode again when the installation finishes.';
          return;
        }
      }
      const result = await BarcodeScanner.scan();
      const scanned = result.barcodes?.find(item => item.rawValue || item.displayValue);
      const value = scanned?.rawValue || scanned?.displayValue || '';
      if (!value) {
        notice = 'No barcode was scanned. You can try again or enter the SKU manually.';
        return;
      }
      posBarcode = value;
      addBarcodeValue(value);
    } catch (err) {
      error = err?.message || 'Unable to open the barcode scanner. Enter the SKU manually.';
    } finally {
      busy = false;
    }
  }

  function addPaymentLine() {
    posPayments = [...posPayments, { method: 'cash', amount: '', reference: '' }];
  }

  function updatePaymentLine(index, changes) {
    posPayments = posPayments.map((line, i) => i === index
      ? { ...line, ...changes }
      : line);
  }

  function removePaymentLine(index) {
    if (posPayments.length === 1) return;
    posPayments = posPayments.filter((_, i) => i !== index);
  }

  function paymentLineAmount(line, index) {
    const amount = line.amount === '' && posPayments.length === 1 ? posTotal : Number(line.amount);
    return Number.isFinite(amount) ? Number(amount.toFixed(2)) : 0;
  }

  async function startMpesaPayment(index) {
    const line = posPayments[index];
    const amount = paymentLineAmount(line, index);
    if (!amount || !mpesaPhone.trim() || !posCart.length) {
      error = 'Enter a Kenyan mobile number, set the M-Pesa amount and add items first.';
      return;
    }
    if (amount % 1 !== 0) {
      error = 'M-Pesa STK Push accepts whole KES amounts only.';
      return;
    }
    busy = true; error = ''; notice = '';
    try {
      const result = await api('/payments/mpesa/stkpush', { method: 'POST', body: JSON.stringify({
        amount, phone: mpesaPhone.trim(), reference: 'INVENTRA POS', description: 'Inventra POS checkout'
      }) });
      updatePaymentLine(index, { amount: amount.toFixed(2), intentId: result.id, status: 'pending', reference: '' });
      notice = 'STK Push sent. Ask the customer to approve the prompt, then check its status.';
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function startCardPayment(index) {
    const line = posPayments[index];
    const amount = paymentLineAmount(line, index);
    if (!amount || !posCart.length) { error = 'Set a valid card amount and add items first.'; return; }
    const checkoutWindow = window.open('about:blank', '_blank');
    if (!checkoutWindow) {
      error = 'Allow pop-ups for Inventra so the secure card checkout can open without losing your POS basket.';
      return;
    }
    busy = true; error = ''; notice = '';
    try {
      const result = await api('/payments/card/checkout', { method: 'POST', body: JSON.stringify({
        amount, description: 'TouchIn POS checkout'
      }) });
      updatePaymentLine(index, { amount: amount.toFixed(2), intentId: result.id, status: 'pending', reference: '' });
      checkoutWindow.location.href = result.checkout_url;
      notice = 'Secure card checkout opened. Complete payment, then check its status here.';
    } catch (err) { if (checkoutWindow) checkoutWindow.close(); error = err.message; }
    finally { busy = false; }
  }

  async function checkProviderPayment(index) {
    const line = posPayments[index];
    if (!line?.intentId) return;
    busy = true; error = '';
    try {
      const result = await api(`/payments/${line.intentId}`);
      if (result.status === 'paid') {
        updatePaymentLine(index, { status: 'paid', reference: `INVENTRA-PAY:${line.intentId}` });
        notice = `${line.method === 'mpesa' ? 'M-Pesa' : 'Card'} payment confirmed by the provider. Complete checkout to record the sale.`;
      } else {
        updatePaymentLine(index, { status: result.status });
        if (result.status === 'failed') error = 'Payment was not completed. You can retry this payment.';
        else notice = 'Payment is still pending provider confirmation.';
      }
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function checkoutPOS(event) {
    event.preventDefault();
    if (busy) return;
    if (!posShift) { error = 'Open a cashier shift before checking out.'; return; }
    if (!posCart.length) { error = 'Add at least one product to the cart.'; return; }

    const payments = posPayments.map((line, index) => ({
      method: line.method,
      amount: paymentLineAmount(line, index),
      reference: line.reference || null
    }));
    const cashDue = payments.filter(line => line.method === 'cash').reduce((sum, line) => sum + line.amount, 0);
    const tendered = cashDue > 0 ? Number(cashReceived) : 0;
    if (cashDue > 0 && (!Number.isFinite(tendered) || tendered + 0.0001 < cashDue)) {
      error = 'Cash received must cover the cash portion of this sale.';
      return;
    }
    if (payments.some(line => !line.amount || line.amount <= 0) ||
        Math.abs(payments.reduce((sum, line) => sum + line.amount, 0) - posTotal) > 0.009) {
      error = 'Payment amounts must add up exactly to the order total.';
      return;
    }
    const unpaidProvider = posPayments.find(line =>
      line.method !== 'cash' && (!line.intentId || line.status !== 'paid' || !String(line.reference || '').startsWith('INVENTRA-PAY:')));
    if (unpaidProvider) {
      error = `Confirm the ${unpaidProvider.method === 'mpesa' ? 'M-Pesa' : 'card'} payment before completing checkout.`;
      return;
    }

    busy = true; error = ''; notice = '';
    const receiptLines = posCart.map(line => ({ ...line }));
    try {
      if (!posCheckoutKey) posCheckoutKey = crypto.randomUUID();
      const sale = await api('/sales', { method: 'POST', headers: { 'Idempotency-Key': posCheckoutKey }, body: JSON.stringify({
        branch_id: Number(posBranchId), customer: posCustomer.trim() || null,
        customer_id: posCustomerId ? Number(posCustomerId) : null,
        shift_id: posShift.id,
        items: posCart.map(line => ({ product_id: line.product_id, quantity: line.quantity })),
        payments
      }) });
      lastReceipt = { ...sale, receiptLines, cashReceived: tendered, changeDue: Math.max(0, tendered - cashDue) };
      posCart = []; posCustomer = ''; posCustomerId = ''; posPayments = [{ method: 'cash', amount: '', reference: '' }]; cashReceived = '';
      posSearch = ''; posCategory = 'all'; mpesaPhone = '';
      paymentIntentId = ''; providerPaymentStatus = ''; cardIntentId = ''; cardPaymentStatus = ''; posCheckoutKey = '';
      notice = `Sale #${sale.id} completed. Receipt is ready.`;
      await refreshData();
      await loadCurrentShift();
      await loadFinance();
    } catch (err) {
      const containsProviderPayment = payments.some(line => line.method !== 'cash');
      if (containsProviderPayment) {
        error = `Payment may already have been received. Keep this checkout open, check your connection, and retry the sale before starting another payment. Details: ${err.message}`;
      } else if (err instanceof TypeError || !navigator.onLine) {
        const payload = {
          branch_id: Number(posBranchId), customer: posCustomer.trim() || null,
          customer_id: posCustomerId ? Number(posCustomerId) : null,
          shift_id: posShift.id,
          items: posCart.map(line => ({ product_id: line.product_id, quantity: line.quantity })),
          payments
        };
        try {
          const key = posCheckoutKey || crypto.randomUUID();
          await queueSale({ key, tenantId: user?.tenant_id, ownerUserId: Number(user?.user_id), payload, receiptLines, createdAt: new Date().toISOString() });
          posCheckoutKey = '';
          await refreshOfflineQueue();
          posCart = []; posCustomer = ''; posCustomerId = ''; cashReceived = '';
          notice = 'Connection lost. Cash sale saved on this device and queued for sync; it is NOT yet recorded in business reports.';
          error = '';
        } catch (queueError) { error = `Could not save offline sale: ${queueError.message}`; }
      } else { error = err.message; }
    }
    finally { busy = false; }
  }

  async function loadReceipt(sale) {
    receiptLoadingId = sale.id; error = '';
    try {
      const detail = await api('/sales/' + sale.id);
      const receiptLines = (detail.items || []).map(item => {
        const product = products.find(row => Number(row.id) === Number(item.product_id));
        return { product_id: item.product_id, name: product?.name || ('Product #' + item.product_id), sku: product?.sku || '', quantity: item.quantity, unit_price: item.unit_price };
      });
      const cashTender = (detail.payments || []).filter(payment => payment.method === 'cash').reduce((sum, payment) => sum + Number(payment.amount || 0), 0);
      lastReceipt = { ...detail, receiptLines, cashReceived: cashTender, changeDue: null, historical: true };
      notice = 'Receipt #' + detail.id + ' loaded. You can print another copy.';
      window.setTimeout(() => document.getElementById('pos-receipt')?.scrollIntoView({ behavior: 'smooth', block: 'start' }), 50);
    } catch (err) { error = 'Could not retrieve receipt #' + sale.id + ': ' + err.message; }
    finally { receiptLoadingId = null; }
  }

  async function shareReceipt() {
    if (!lastReceipt) return;
    const lines = (lastReceipt.receiptLines || []).map(line => `${line.name} × ${line.quantity} — ${money(line.unit_price * line.quantity)}`);
    const message = [
      user?.business_name || 'INVENTRA',
      `Receipt #${lastReceipt.id}`,
      lastReceipt.created_at ? new Date(lastReceipt.created_at).toLocaleString('en-KE') : 'Just now',
      ...lines,
      `Total: ${money(lastReceipt.total)}`,
      `Payment: ${lastReceipt.payments?.map(payment => payment.method.toUpperCase() + ' ' + money(payment.amount)).join(', ') || 'CASH'}`
    ].join('\n');
    try {
      if (navigator.share) { await navigator.share({ title: `Receipt #${lastReceipt.id}`, text: message }); notice = 'Receipt shared.'; }
      else if (navigator.clipboard?.writeText) { await navigator.clipboard.writeText(message); notice = 'Receipt details copied. Paste them into WhatsApp or a message.'; }
      else throw new Error('Sharing is not available in this browser. Use Print receipt instead.');
    } catch (err) { if (err.name !== 'AbortError') error = err.message || 'Could not share receipt.'; }
  }

  function printReceipt() { window.print(); }

  async function loadSaleReturns() {
    saleReturns = [];
    if (!returnForm.sale_id) return;
    try { saleReturns = await api(`/sales/${returnForm.sale_id}/returns`) || []; }
    catch (err) { error = err.message; }
    if (selectedReturnSale?.items?.length && !selectedReturnSale.items.some(item => String(item.id) === String(returnForm.sale_item_id))) {
      returnForm.sale_item_id = String(selectedReturnSale.items[0].id);
    }
  }

  async function createSaleReturn(event) {
    event.preventDefault(); busy = true; error = ''; notice = '';
    try {
      const result = await api(`/sales/${returnForm.sale_id}/returns`, { method: 'POST', body: JSON.stringify({
        reason: returnForm.reason, refund_method: returnForm.refund_method, restock: returnForm.restock,
        items: [{ sale_item_id: Number(returnForm.sale_item_id), quantity: Number(returnForm.quantity) }]
      }) });
      notice = `Return ${result.return_number} recorded. Refund amount: ${money(result.refund_amount)}.`;
      returnForm = { ...returnForm, quantity: 1, reason: '' };
      await loadSaleReturns(); await refreshData();
    } catch (err) { error = err.message; }
    finally { busy = false; }
  }

  async function voidSale(id) {
    if (!confirm('Void this sale and return its items to stock?')) return;
    busy = true; error = ''; notice = '';
    try { await api(`/sales/${id}/void`, { method: 'POST' }); notice = 'Sale voided and stock restored.'; await refreshData(); }
    catch (err) { error = err.message; }
    finally { busy = false; }
  }

  onMount(() => {
    const resetToken = new URLSearchParams(window.location.hash.replace(/^#/, '')).get('reset_token');
    if (resetToken) {
      token = ''; user = null;
      localStorage.removeItem('touchin_token'); localStorage.removeItem('touchin_user');
      resetForm.token = resetToken; authMode = 'reset-confirm';
    }
    const onlineHandler = () => syncOfflineSales();
    window.addEventListener('online', onlineHandler);
    if ('serviceWorker' in navigator) navigator.serviceWorker.register('/sw.js').catch(() => {});
    if (token) {
      loadPlatformAccess().then(loadMemberships).then(loadPaymentConfig).then(refreshData).then(loadStockBatches).then(loadStockTransfers).then(loadCurrentShift).then(loadFinance).then(refreshOfflineQueue).then(syncOfflineSales);
    }
    return () => { window.removeEventListener('online', onlineHandler); stopDesktopBarcodeScanner(); };
  });
</script>

<svelte:head>
  <title>Inventra — Business Dashboard</title>
  <meta name="description" content="Manage products, stock, branches and sales with Inventra." />
</svelte:head>

{#if !token}
  <main class="auth-shell">
    <section class="auth-visual">
      <div class="brand"><span class="brand-mark">I</span><span>inven<span class="brand-accent">tra</span></span></div>
      <div class="auth-copy">
        <span class="eyebrow">INVENTORY, IN CONTROL</span>
        <h1>Know your stock.<br /><em>Grow your business.</em></h1>
        <p>One clear dashboard for products, branches, stock movement and sales performance.</p>
        <div class="visual-stats">
          <div><strong>01</strong><span>One live stock ledger</span></div>
          <div><strong>∞</strong><span>Room to grow with your team</span></div>
        </div>
      </div>
      <div class="auth-foot">Built for businesses that keep moving.</div>
    </section>
    <section class="auth-panel">
      <div class="auth-card">
        <div class="mobile-brand brand"><span class="brand-mark">I</span><span>inven<span class="brand-accent">tra</span></span></div>
        <span class="eyebrow">{authMode === 'login' ? 'WELCOME BACK' : authMode === 'register' ? 'GET STARTED' : authMode === 'reset-request' ? 'ACCOUNT RECOVERY' : 'SECURE YOUR ACCOUNT'}</span>
        <h2>{authMode === 'login' ? 'Sign in to Inventra' : authMode === 'register' ? 'Create your business account' : authMode === 'reset-request' ? 'Reset your password' : 'Choose a new password'}</h2>
        <p class="muted">{authMode === 'login' ? 'Access your business inventory and sales.' : authMode === 'register' ? 'Set up your business account in a few steps.' : authMode === 'reset-request' ? 'Enter your account email and we will send a secure reset link if it matches an account.' : 'Your reset link is valid for 30 minutes and can only be used once.'}</p>
        {#if error}<div class="alert error">{error}</div>{/if}
        {#if notice}<div class="alert success">{notice}</div>{/if}
        {#if authMode === 'reset-request'}
          <form onsubmit={requestPasswordReset} class="form-stack">
            <label>Email address<input type="email" bind:value={authForm.email} required autocomplete="email" placeholder="you@company.com" /></label>
            <button class="btn primary full" disabled={busy}>{busy ? 'Sending…' : 'Send reset link'} <span>→</span></button>
          </form>
          <p class="switch-auth"><button class="text-button" onclick={() => { authMode = 'login'; error = ''; notice = ''; }}>← Back to sign in</button></p>
        {:else if authMode === 'reset-confirm'}
          <form onsubmit={confirmPasswordReset} class="form-stack">
            <label>New password<input type="password" bind:value={resetForm.password} required minlength="10" maxlength="128" autocomplete="new-password" placeholder="At least 10 characters" /></label>
            <label>Confirm new password<input type="password" bind:value={resetForm.confirmPassword} required minlength="10" maxlength="128" autocomplete="new-password" placeholder="Enter it again" /></label>
            <button class="btn primary full" disabled={busy}>{busy ? 'Updating…' : 'Update password'} <span>→</span></button>
          </form>
          <p class="switch-auth"><button class="text-button" onclick={() => { authMode = 'login'; resetForm = { token: '', password: '', confirmPassword: '' }; error = ''; }}>← Back to sign in</button></p>
        {:else}
          <form onsubmit={submitAuth} class="form-stack">
            {#if authMode === 'register'}
              <label>Business name<input bind:value={authForm.business_name} required maxlength="100" placeholder="e.g. Nabibia Stores" /></label>
              <label>Your full name<input bind:value={authForm.full_name} required maxlength="100" placeholder="Full name" /></label>
            {/if}
            <label>Email address<input type="email" bind:value={authForm.email} required autocomplete="email" placeholder="you@company.com" /></label>
            <label>Password<input type="password" bind:value={authForm.password} required minlength="10" maxlength="128" autocomplete={authMode === 'login' ? 'current-password' : 'new-password'} placeholder="At least 10 characters" /></label>
            {#if authMode === 'register'}
              <label>Confirm password<input type="password" bind:value={authConfirmPassword} required minlength="10" maxlength="128" autocomplete="new-password" placeholder="Enter the same password again" /></label>
            {/if}
            <button class="btn primary full" disabled={busy}>{busy ? 'Please wait…' : authMode === 'login' ? 'Sign in' : 'Create business account'} <span>→</span></button>
          </form>
          {#if authMode === 'login'}
            <p class="switch-auth"><button class="text-button" onclick={beginPasswordReset}>Forgot password?</button></p>
          {/if}
          <p class="switch-auth">{authMode === 'login' ? 'New to Inventra?' : 'Already have an account?'} <button class="text-button" onclick={() => { authMode = authMode === 'login' ? 'register' : 'login'; authForm.password = ''; authConfirmPassword = ''; error = ''; notice = ''; }}> {authMode === 'login' ? 'Create an account' : 'Sign in'}</button></p>
        {/if}
        <p class="security-note"><span>⌑</span> Secure sessions · Your business data stays separate</p>
      </div>
    </section>
  </main>
{:else}
  <div class="app-shell">
    <aside class="sidebar">
      <a class="brand sidebar-brand" href="#overview" onclick={() => view = 'overview'}><span class="brand-mark">I</span><span>inven<span class="brand-accent">tra</span></span></a>
      <div class="workspace-label">BUSINESS DASHBOARD</div>
      <nav>
        {#each nav.filter(item => item.id !== 'team' || user?.role === 'owner').filter(item => item.id !== 'activity' || ['owner', 'manager'].includes(user?.role)).filter(item => item.id !== 'platform' || isPlatformAdmin) as item}
          <button class:active={view === item.id} class="nav-link" aria-current={view === item.id ? 'page' : undefined} title={item.label} onclick={() => { view = item.id; error = ''; if (item.id === 'team') loadTeam(); if (item.id === 'activity') loadAudit(); if (item.id === 'sessions') loadSessions(); if (item.id === 'purchasing') loadPurchasing(); if (item.id === 'stocktakes') loadStocktakes(); if (item.id === 'finance') loadFinance(); if (item.id === 'billing') loadBilling(); }}><span class="nav-icon" aria-hidden="true">{item.icon}</span><span class="nav-label">{item.label}</span>{#if (item.id === 'stock' || item.id === 'alerts') && lowStock.length}<span class="nav-count" aria-label={`${lowStock.length} low-stock alerts`}>{lowStock.length}</span>{/if}</button>
        {/each}
        <button class="nav-link signout-nav-link" type="button" onclick={logout} disabled={busy} title="Sign out">
          <span class="nav-icon" aria-hidden="true">↪</span><span class="nav-label">Sign out</span>
        </button>
      </nav>
      <div class="sidebar-bottom">
        <div class="help-card"><span class="help-icon">✦</span><strong>Keep stock moving</strong><p>Record every receipt and sale to keep your numbers reliable.</p></div>
        <div class="profile" aria-label="Signed-in account">
          <span class="avatar">{(user?.full_name || 'U').slice(0,1).toUpperCase()}</span>
          <span class="profile-copy"><strong>{user?.full_name || 'Business user'}</strong><small>{user?.role || 'owner'}</small></span>
        </div>
        <button class="signout-button sidebar-signout" type="button" onclick={logout} disabled={busy}>
          <span aria-hidden="true">↪</span> Sign out
        </button>
      </div>
    </aside>

    <main class="main-area">
      <header class="topbar">
        <div class="crumb"><span>Business Dashboard</span><b>/</b><strong>{nav.find(item => item.id === view)?.label || 'Overview'}</strong></div>
        <div class="top-actions"><span class="live-dot"></span><span>Business dashboard live</span>{#if memberships.length > 1}<select class="workspace-switch" aria-label="Switch business" value={String(user?.tenant_id || '')} disabled={busy} onchange={switchWorkspace}>{#each memberships as membership}<option value={membership.tenant_id}>{membership.business_name} · {membership.role}</option>{/each}</select>{/if}<button class="icon-button" title="Refresh data" onclick={refreshData}>↻</button><button class="signout-button topbar-signout" type="button" onclick={logout} disabled={busy}><span aria-hidden="true">↪</span> Sign out</button></div>
      </header>
      <div class="page-content">
        {#if error}<div class="alert error">{error}<button onclick={() => error = ''}>×</button></div>{/if}
        {#if notice}<div class="alert success">{notice}<button onclick={() => notice = ''}>×</button></div>{/if}
        {#if view === 'platform' && isPlatformAdmin}
          <PlatformAdmin apiBase={API_BASE} {token} />
        {:else if view === 'billing'}
          <div class="page-heading"><div><span class="eyebrow">INVENTRA SUBSCRIPTION</span><h1>Plans & billing</h1><p>Choose a plan for this business and manage M-Pesa subscription payments.</p></div><button class="btn secondary" onclick={loadBilling}>↻ Refresh</button></div>
          {#if billingCurrent}
            <section class="panel"><div class="panel-heading"><div><h3>Current subscription</h3><p>Your selected plan and payment status.</p></div></div>
              <div class="metric-grid"><article class="metric-card"><span>Plan</span><strong>{billingCurrent.plan || 'Free'}</strong></article><article class="metric-card"><span>Status</span><strong>{billingCurrent.status}</strong></article><article class="metric-card"><span>Monthly amount</span><strong>{money(billingCurrent.amount_kes || 0)}</strong></article></div>
              {#if billingCurrent.renews_at}<p class="muted">Next renewal: {dateLabel(billingCurrent.renews_at)}</p>{/if}
            </section>
          {/if}
          <section class="panel"><div class="panel-heading"><div><h3>Available plans</h3><p>Starter and Business currently cost KSh 500 per month. Enterprise is quoted separately.</p></div></div>
            <div class="metric-grid">{#each billingPlans as plan}<article class="metric-card"><span>{plan.name}</span><strong>{plan.slug === 'enterprise' ? 'Custom' : money(plan.monthly_price_kes)}</strong><small>per month · {plan.features}</small>
              {#if plan.monthly_price_kes > 0 && plan.slug !== 'enterprise'}<button class="btn secondary" type="button" onclick={() => billingPlan = plan.slug}>{billingPlan === plan.slug ? 'Selected' : 'Choose plan'}</button>{:else if plan.slug === 'free'}<small>Free plan</small>{:else}<small>Contact support for a quote.</small>{/if}
            </article>{/each}</div>
            <form class="form-stack" onsubmit={startSubscriptionPayment}>
              <label>Selected paid plan<select bind:value={billingPlan}>{#each billingPlans.filter(plan => plan.monthly_price_kes > 0 && plan.slug !== 'enterprise') as plan}<option value={plan.slug}>{plan.name} · {money(plan.monthly_price_kes)}/month</option>{/each}</select></label>
              <label>M-Pesa phone number<input bind:value={billingPhone} inputmode="tel" autocomplete="tel" placeholder="07XXXXXXXX or 2547XXXXXXXX" required /></label>
              <button class="btn primary" type="submit" disabled={billingBusy}>{billingBusy ? 'Sending STK prompt…' : 'Pay subscription with M-Pesa'}</button>
              <small class="muted">Your paid plan activates only after Safaricom confirms the exact amount, phone number and receipt through the secured callback.</small>
            </form>
          </section>
          <section class="panel"><div class="panel-heading"><div><h3>Subscription payment history</h3><p>Latest M-Pesa subscription attempts for this business.</p></div></div>
            {#if billingPayments.length}<div class="table-wrap"><table><thead><tr><th>Date</th><th>Plan</th><th>Amount</th><th>Status</th><th>Receipt</th></tr></thead><tbody>{#each billingPayments as payment}<tr><td>{dateLabel(payment.created_at)}</td><td>{payment.plan}</td><td>{money(payment.amount_kes)}</td><td>{payment.status}</td><td>{payment.receipt || '—'}</td></tr>{/each}</tbody></table></div>{:else}<p class="muted">No subscription payments yet.</p>{/if}
          </section>
          <section class="panel"><div class="panel-heading"><div><h3>Platform announcements</h3><p>Updates from the Inventra team.</p></div></div>
            {#if platformAnnouncements.length}{#each platformAnnouncements as item}<article class="platform-announcement-item"><strong>{item.title}</strong><p>{item.body}</p><small>{dateLabel(item.created_at)}</small></article>{/each}{:else}<p class="muted">No current announcements.</p>{/if}
          </section>
          <section class="panel"><div class="panel-heading"><div><h3>Contact support</h3><p>Submit an issue to the Inventra support team and track its status.</p></div></div>
            <form class="form-stack" onsubmit={submitSupportTicket}>
              <label>Subject<input bind:value={supportForm.subject} maxlength="160" required placeholder="What do you need help with?" /></label>
              <label>Details<textarea bind:value={supportForm.message} maxlength="5000" rows="4" required placeholder="Describe the issue…"></textarea></label>
              <button class="btn primary" type="submit" disabled={supportBusy}>{supportBusy ? 'Submitting…' : 'Submit support request'}</button>
            </form>
            {#if supportTickets.length}<div class="table-wrap"><table><thead><tr><th>Submitted</th><th>Subject</th><th>Status</th></tr></thead><tbody>{#each supportTickets as ticket}<tr><td>{dateLabel(ticket.created_at)}</td><td>{ticket.subject}</td><td>{ticket.status}</td></tr>{/each}</tbody></table></div>{/if}
          </section>
        {:else if view === 'overview'}
          <div class="page-heading"><div><span class="eyebrow">BUSINESS SNAPSHOT</span><h1>Good {new Date().getHours() < 12 ? 'morning' : new Date().getHours() < 17 ? 'afternoon' : 'evening'}, {(user?.full_name || 'there').split(' ')[0]}.</h1><p>A clear view of today's activity and your business performance.</p></div><button class="btn secondary" onclick={refreshData} disabled={loading}>↻ {loading ? 'Refreshing…' : 'Refresh overview'}</button></div>
          <section class="metric-grid overview-metrics">
            <article class="metric-card"><div class="metric-top"><span>Today's revenue</span><span class="metric-icon green">↗</span></div><strong>{money(posTodayRevenue)}</strong><small>Completed sales today</small></article>
            <article class="metric-card"><div class="metric-top"><span>Orders today</span><span class="metric-icon blue">▤</span></div><strong>{posTodaySales.length}</strong><small>Completed transactions</small></article>
            <article class="metric-card"><div class="metric-top"><span>Sales revenue</span><span class="metric-icon violet">◈</span></div><strong>{money(summary.totals?.revenue)}</strong><small>{summary.totals?.orders || 0} orders in report range</small></article>
            <article class="metric-card"><div class="metric-top"><span>Total products</span><span class="metric-icon violet">▦</span></div><strong>{products.length}</strong><small>Items in your catalogue</small></article>
            <article class="metric-card"><div class="metric-top"><span>Branches</span><span class="metric-icon blue">⌂</span></div><strong>{branches.length}</strong><small>Business locations</small></article>
            <article class="metric-card"><div class="metric-top"><span>Low-stock alerts</span><span class="metric-icon orange">!</span></div><strong>{lowStock.length}</strong><small>{lowStock.length ? 'Items need replenishment' : 'Stock levels look healthy'}</small></article>
          </section>
          <section class="pos-daily-summary" aria-label="Today's business summary">
            <article><span>Sales today</span><strong>{money(posTodayRevenue)}</strong><small>{posTodaySales.length} completed orders</small></article>
            <article><span>Cash received</span><strong>{money(posTodayCash)}</strong><small>Confirmed cash payments</small></article>
            <article><span>M-Pesa received</span><strong>{money(posTodayMpesa)}</strong><small>Recorded M-Pesa payments</small></article>
            <article><span>Expenses today</span><strong>{money(posTodayExpenses)}</strong><small>Recorded expenses</small></article>
            <article class="pos-summary-net"><span>After expenses</span><strong>{money(posTodayNetBeforeStockCost)}</strong><small>Before cost of goods and refunds</small></article>
          </section>
          {#if !posShift}
            <section class="panel shift-panel">
              <div><h3>Cashier shift</h3><p>Open a shift before starting checkout.</p></div>
              <form class="shift-form" onsubmit={startCashierShift}>
                <label>Branch<select bind:value={posBranchId} required><option value="">Choose branch</option>{#each branches as branch}<option value={branch.id}>{branch.name}</option>{/each}</select></label>
                <label>Opening float (KES)<input type="number" min="0" step="0.01" bind:value={shiftFloat} required /></label>
                <button class="btn primary" disabled={busy || !branches.length}>Open shift</button>
              </form>
            </section>
          {:else}
            <div class="pos-active-shift overview-shift-panel"><span><i class="live-dot"></i> Shift open · {branches.find(branch => Number(branch.id) === Number(posShift.branch_id))?.name || 'Selected branch'}</span><button class="text-button" onclick={() => view = 'reports'}>Shift reports & close →</button></div>
          {/if}
          {#if pendingOfflineSales.length || syncingOffline}
            <div class="alert warning offline-queue">
              <div><strong>{syncingOffline ? 'Synchronising offline sales…' : `${pendingOfflineSales.length} offline sale(s) awaiting confirmation`}</strong><p>Saved on this device. They are not included in reports until the server confirms them.</p></div>
              <button class="text-button" onclick={syncOfflineSales} disabled={syncingOffline || !navigator.onLine || !syncableOfflineSales.length}>Retry sync</button>
              {#each pendingOfflineSales as item}
                <div class="offline-queue-item"><span>Saved {new Date(item.createdAt).toLocaleString('en-KE')} · {(item.payload?.items || []).length} item line(s)</span>{#if Number(item.ownerUserId) === Number(user?.user_id)}<small>Saved by your cashier account</small>{:else if item.ownerUserId}<small>Saved by another cashier. Sign in with that account to sync.</small>{:else}<small>Older sale has no recorded cashier identity. Manual review is required.</small>{/if}<span class="status-pill">{item.status || 'queued'}</span>{#if item.lastError}<small>{item.lastError}</small>{/if}</div>
              {/each}
            </div>
          {/if}
          <div use:mountReactInsights={{
            todayRevenue: posTodayRevenue,
            ordersToday: posTodaySales.length,
            productCount: products.length,
            lowStockCount: lowStock.length,
            apiBase: API_BASE
          }}></div>
          <section class="content-grid">
            <article class="panel recent-panel"><div class="panel-heading"><div><h3>Recent sales</h3><p>Latest transactions from your business</p></div><button class="text-button" onclick={() => view = 'sales'}>View all →</button></div>
              {#if sales.length}
                <div class="table-wrap"><table><thead><tr><th>Sale</th><th>Customer</th><th>Date</th><th class="right">Total</th><th>Status</th><th>Receipt</th></tr></thead><tbody>{#each sales.slice(0,6) as sale}<tr><td class="strong">#{sale.id}</td><td>{sale.customer || 'Walk-in'}</td><td>{dateLabel(sale.created_at)}</td><td class="right strong">{money(sale.total)}</td><td><span class:muted-status={sale.status === 'voided'} class="status-pill">{sale.status}</span></td><td><button class="text-button" onclick={() => loadReceipt(sale)} disabled={receiptLoadingId === sale.id || sale.status !== 'completed'}>{receiptLoadingId === sale.id ? 'Loading…' : 'Reprint'}</button></td></tr>{/each}</tbody></table></div>
              {:else}<div class="empty-state"><span>↗</span><strong>No sales recorded yet</strong><p>Your completed sales will appear here.</p><button class="btn secondary" onclick={() => view = 'sales'}>Record a sale</button></div>{/if}
            </article>
            <article class="panel alert-panel"><div class="panel-heading"><div><h3>Stock attention</h3><p>Products at or below reorder level</p></div><span class="count-badge">{lowStock.length}</span></div>
              {#if lowStock.length}
                <div class="attention-list">{#each lowStock.slice(0,6) as item}<div class="attention-item"><span class="product-avatar">{item.product?.slice(0,1) || 'P'}</span><div class="attention-copy"><strong>{item.product}</strong><small>{item.branch} · {item.sku}</small></div><span class="quantity-warning">{item.quantity} left</span></div>{/each}</div>
              {:else}<div class="healthy-state"><span>✓</span><strong>All clear</strong><p>No products are below their reorder level.</p></div>{/if}
              <button class="text-button panel-link" onclick={() => view = 'stock'}>Open stock control →</button>
            </article>
          </section>
          <section class="content-grid overview-bottom-grid">
            <article class="panel"><div class="panel-heading"><div><h3>Top products</h3><p>Best performers by sales revenue</p></div><button class="text-button" onclick={() => view = 'reports'}>View reports →</button></div>
              {#if topProducts.length}
                <div class="rank-list">{#each topProducts.slice(0,5) as item, i}<div class="rank-item"><span class="rank-number">{String(i+1).padStart(2,'0')}</span><div class="rank-copy"><strong>{item.name}</strong><small>{item.units_sold} units sold · {item.sku}</small></div><b>{money(item.revenue)}</b></div>{/each}</div>
              {:else}<div class="empty-state small"><strong>No product sales yet</strong><p>Your best-selling products will appear here after sales are recorded.</p></div>{/if}
            </article>
            <article class="panel quick-panel"><div class="panel-heading"><div><h3>Quick actions</h3><p>Common tasks, one click away</p></div></div><div class="quick-actions"><button onclick={() => view = 'pos'}><span class="quick-icon green">▣</span><span><strong>Open POS</strong><small>Start a checkout</small></span><b>→</b></button><button onclick={() => view = 'products'}><span class="quick-icon violet">＋</span><span><strong>Add product</strong><small>Expand your catalogue</small></span><b>→</b></button><button onclick={() => view = 'stock'}><span class="quick-icon blue">⇄</span><span><strong>Receive stock</strong><small>Update quantities</small></span><b>→</b></button><button onclick={() => view = 'reports'}><span class="quick-icon orange">▥</span><span><strong>View reports</strong><small>Review performance</small></span><b>→</b></button></div></article>
          </section>
        {:else if view === 'products'}
          <div class="page-heading"><div><span class="eyebrow">CATALOGUE</span><h1>Products</h1><p>Manage the items your business buys and sells.</p></div></div>
          <section class="content-grid management-grid">
            <article class="panel"><div class="panel-heading"><div><h3>Add a product</h3><p>Enter product details and pricing</p></div></div>{#if user?.role === 'owner' || user?.role === 'manager'}
            <form class="form-stack compact" onsubmit={createProduct}><label>Product name<input bind:value={productForm.name} required placeholder="e.g. 2L cooking oil" /></label><div class="field-row"><label>SKU<input bind:value={productForm.sku} required placeholder="SKU-001" /></label><label>Category<input bind:value={productForm.category} placeholder="Food, electronics…" /></label></div><label>Barcode (optional)<input bind:value={productForm.barcode} maxlength="100" placeholder="EAN / UPC / Code 128" /></label><div class="field-row"><label>Selling price (KES)<input type="number" min="0" step="0.01" bind:value={productForm.unit_price} required /></label><label>Cost price (KES)<input type="number" min="0" step="0.01" bind:value={productForm.cost_price} required /></label></div><label>Reorder level<input type="number" min="0" bind:value={productForm.reorder_level} /></label><button class="btn primary" disabled={busy}>Save product <span>→</span></button></form>
            {:else}<p class="muted">Only owners and managers can change the product catalogue.</p>{/if}</article>
            <article class="panel"><div class="panel-heading"><div><h3>Product catalogue</h3><p>{products.length} products registered</p></div></div>{#if products.length}<div class="table-wrap"><table><thead><tr><th>Product</th><th>SKU</th><th>Barcode</th><th>Category</th><th class="right">Price</th></tr></thead><tbody>{#each products as product}<tr><td class="strong">{product.name}</td><td><code>{product.sku}</code></td><td><code>{product.barcode || '—'}</code></td><td>{product.category || '—'}</td><td class="right strong">{money(product.unit_price)}</td></tr>{/each}</tbody></table></div>{:else}<div class="empty-state small"><strong>No products yet</strong><p>Add your first product using the form.</p></div>{/if}</article>
          </section>
        {:else if view === 'branches'}
          <div class="page-heading"><div><span class="eyebrow">LOCATIONS</span><h1>Branches</h1><p>Keep every business location organised.</p></div></div>
          <section class="content-grid management-grid">
            <article class="panel"><div class="panel-heading"><div><h3>Add a branch</h3><p>Create a new stock location</p></div></div>{#if user?.role === 'owner' || user?.role === 'manager'}
            <form class="form-stack compact" onsubmit={createBranch}><label>Branch name<input bind:value={branchForm.name} required placeholder="e.g. Nairobi CBD" /></label><label>Branch code<input bind:value={branchForm.code} required maxlength="20" placeholder="NBO-01" /></label><label>Address (optional)<input bind:value={branchForm.address} placeholder="Street, town" /></label><button class="btn primary" disabled={busy}>Save branch <span>→</span></button></form>
            {:else}<p class="muted">Only owners and managers can manage branches.</p>{/if}</article>
            <article class="panel"><div class="panel-heading"><div><h3>Your branches</h3><p>{branches.length} locations</p></div></div>{#if branches.length}<div class="branch-list">{#each branches as branch}<div class="branch-item"><span class="branch-icon">⌂</span><div><strong>{branch.name}</strong><small>{branch.code} · {branch.address || 'No address added'}</small></div><span class:inactive={!branch.is_active} class="status-pill">{branch.is_active ? 'Active' : 'Inactive'}</span></div>{/each}</div>{:else}<div class="empty-state small"><strong>No branches yet</strong><p>Add your first business location.</p></div>{/if}</article>
          </section>
        {:else if view === 'stock'}
          <div class="page-heading"><div><span class="eyebrow">INVENTORY OPERATIONS</span><h1>Stock control</h1><p>Receive, adjust and move stock between branches with a complete audit trail.</p></div><div class="page-actions"><button class="btn secondary" onclick={loadStockTransfers}>↻ Refresh transfers</button><button class="btn secondary" onclick={() => downloadCSV('stock')}>Export stock CSV ↓</button></div></div>
          <section class="content-grid management-grid">
            <article class="panel"><div class="panel-heading"><div><h3>Receive stock</h3><p>Incoming quantities are added to the stock ledger</p></div></div><form class="form-stack compact" onsubmit={receiveStock}><label>Branch<select bind:value={stockForm.branch_id} required><option value="">Choose branch</option>{#each branches as branch}<option value={branch.id}>{branch.name}</option>{/each}</select></label><label>Product<select bind:value={stockForm.product_id} required><option value="">Choose product</option>{#each products as product}<option value={product.id}>{product.name} · {product.sku}</option>{/each}</select></label><label>Quantity received<input type="number" min="1" step="1" bind:value={stockForm.quantity} required /></label><label>Note<input bind:value={stockForm.note} placeholder="Supplier delivery, purchase order…" /></label><button class="btn primary" disabled={busy || !branches.length || !products.length}>Record receipt <span>→</span></button></form></article>
            <article class="panel"><div class="panel-heading"><div><h3>Adjust stock</h3><p>Record damaged, missing or corrected quantities with a reason.</p></div></div><form class="form-stack compact" onsubmit={adjustStock}><label>Branch<select bind:value={adjustStockForm.branch_id} required><option value="">Choose branch</option>{#each branches as branch}<option value={branch.id}>{branch.name}</option>{/each}</select></label><label>Product<select bind:value={adjustStockForm.product_id} required><option value="">Choose product</option>{#each products as product}<option value={product.id}>{product.name} · {product.sku}</option>{/each}</select></label><label>Quantity change<input type="number" step="1" bind:value={adjustStockForm.quantity_change} required /></label><label>Reason<input bind:value={adjustStockForm.note} required placeholder="Damaged, missing, correction…" /></label><button class="btn secondary" disabled={busy || !branches.length || !products.length}>Record adjustment</button></form></article>
            <article class="panel">
              <div class="panel-heading"><div><h3>Request branch transfer</h3><p>Start a controlled request. Stock moves only after approval and dispatch.</p></div></div>
              <form class="form-stack compact" onsubmit={createStockTransfer}>
                <label>From branch<select bind:value={transferForm.from_branch_id} required><option value="">Choose source</option>{#each branches as branch}<option value={branch.id}>{branch.name}</option>{/each}</select></label>
                <label>To branch<select bind:value={transferForm.to_branch_id} required><option value="">Choose destination</option>{#each branches as branch}<option value={branch.id} disabled={String(branch.id) === String(transferForm.from_branch_id)}>{branch.name}</option>{/each}</select></label>
                <label>Product<select bind:value={transferForm.product_id} required><option value="">Choose product</option>{#each products as product}<option value={product.id}>{product.name} · {product.sku}</option>{/each}</select></label>
                <label>Quantity requested<input type="number" min="1" max="10000000" step="1" bind:value={transferForm.quantity} required /></label>
                {#if transferForm.from_branch_id && transferForm.product_id}<p class="stock-availability">Available at source: <strong>{transferAvailableStock}</strong> units. Availability is checked again when dispatching.</p>{/if}
                <label>Reason / note (optional)<input bind:value={transferForm.notes} maxlength="500" placeholder="Branch replenishment, urgent stock…" /></label>
                <button class="btn primary" disabled={busy || !branches.length || !products.length || !transferForm.from_branch_id || !transferForm.to_branch_id || transferForm.from_branch_id === transferForm.to_branch_id || Number(transferForm.quantity) < 1}>Create transfer request →</button>
              </form>
            </article>
            <article class="panel transfer-history-panel">
              <div class="panel-heading"><div><h3>Transfer history</h3><p>{filteredStockTransfers.length} shown · Requests, dispatches and branch receipts.</p></div><button class="text-button" onclick={loadStockTransfers}>Refresh</button></div>
              <div class="transfer-filters"><input aria-label="Search transfers" bind:value={transferSearch} placeholder="Search transfer, branch, product or SKU" /><select aria-label="Filter transfers by status" bind:value={transferStatusFilter}><option value="all">All statuses</option><option value="requested">Requested</option><option value="approved">Approved</option><option value="in_transit">In transit</option><option value="partially_received">Partially received</option><option value="received">Received</option><option value="rejected">Rejected</option><option value="cancelled">Cancelled</option></select></div>
              {#if receivingTransfer}
                <form class="receive-transfer-box form-stack compact" onsubmit={receiveStockTransfer}>
                  <div class="panel-heading"><div><h3>Confirm delivery · {receivingTransfer.transfer_number}</h3><p>{receivingTransfer.product_name} · {receivingTransfer.from_branch_name} to {receivingTransfer.to_branch_name}</p></div><button type="button" class="text-button" onclick={() => receivingTransfer = null}>Close</button></div>
                  <p class="stock-availability">Outstanding: <strong>{receivingTransfer.quantity_dispatched - receivingTransfer.quantity_received}</strong> units</p>
                  <label>Quantity physically received<input type="number" min="1" max={receivingTransfer.quantity_dispatched - receivingTransfer.quantity_received} step="1" bind:value={transferReceiveQuantity} required /></label>
                  <label>Delivery note (optional)<input bind:value={transferReceiveNotes} maxlength="500" placeholder="Condition, delivery note or discrepancy" /></label>
                  <button class="btn primary" disabled={busy || Number(transferReceiveQuantity) < 1 || Number(transferReceiveQuantity) > receivingTransfer.quantity_dispatched - receivingTransfer.quantity_received}>Confirm received quantity →</button>
                </form>
              {/if}
              {#if filteredStockTransfers.length}
                <div class="table-wrap"><table><thead><tr><th>Transfer</th><th>Route / item</th><th class="right">Requested</th><th class="right">Received</th><th>Status</th><th>Actions</th></tr></thead><tbody>
                  {#each filteredStockTransfers as item}
                    <tr>
                      <td class="strong">{item.transfer_number}<small class="sub-cell">{dateLabel(item.created_at)}</small></td>
                      <td>{item.from_branch_name} → {item.to_branch_name}<small class="sub-cell">{item.product_name} · {item.sku}</small></td>
                      <td class="right">{item.quantity_requested}</td><td class="right">{item.quantity_received}/{item.quantity_dispatched || 0}</td>
                      <td><span class:warning={item.status === 'requested' || item.status === 'approved' || item.status === 'in_transit' || item.status === 'partially_received'} class:muted-status={item.status === 'rejected' || item.status === 'cancelled'} class="status-pill">{item.status.replace('_',' ')}</span></td>
                      <td><div class="table-actions">
                        {#if user?.role === 'owner' || user?.role === 'manager'}
                          {#if item.status === 'requested'}<button class="text-button" disabled={busy} onclick={() => stockTransferAction(item.id,'approve')}>Approve</button><button class="text-button danger-text" disabled={busy} onclick={() => stockTransferAction(item.id,'reject')}>Reject</button>
                          {:else if item.status === 'approved'}<button class="text-button" disabled={busy} onclick={() => stockTransferAction(item.id,'dispatch')}>Dispatch</button>
                          {:else if item.status === 'in_transit' || item.status === 'partially_received'}<button class="text-button" disabled={busy} onclick={() => beginReceiveStockTransfer(item)}>Receive</button>{/if}
                          {#if item.status === 'requested'}<button class="text-button danger-text" disabled={busy} onclick={() => stockTransferAction(item.id,'cancel')}>Cancel</button>{/if}
                        {:else if item.status === 'in_transit' || item.status === 'partially_received'}<span class="muted">Awaiting manager receipt</span>{:else}—{/if}
                      </div></td>
                    </tr>
                  {/each}
                </tbody></table></div>
              {:else}<div class="empty-state small"><strong>{stockTransfers.length ? 'No matching transfers' : 'No transfers yet'}</strong><p>{stockTransfers.length ? 'Try another search or status.' : 'Create a transfer request when one branch needs stock from another.'}</p></div>{/if}
            </article>
            <article class="panel"><div class="panel-heading"><div><h3>Current stock</h3><p>{stock.length} branch-product balances</p></div></div>{#if stock.length}<div class="table-wrap"><table><thead><tr><th>Product</th><th>Branch ID</th><th class="right">Quantity</th><th>Status</th></tr></thead><tbody>{#each stock as item}<tr><td><strong>{item.product_name}</strong><small class="sub-cell">{item.sku}</small></td><td>{item.branch_id}</td><td class="right strong">{item.quantity}</td><td>{#if item.low_stock}<span class="status-pill warning">Low stock</span>{:else}<span class="status-pill">Healthy</span>{/if}</td></tr>{/each}</tbody></table></div>{:else}<div class="empty-state small"><strong>No stock balances</strong><p>Receive stock to populate this view.</p></div>{/if}</article>
          </section>
          <section class="content-grid management-grid">
            <article class="panel">
              <div class="panel-heading"><div><h3>Receive a tracked batch</h3><p>Record a lot number and optional expiry date. The stock balance is updated atomically.</p></div></div>
              <form class="form-stack compact" onsubmit={receiveStockBatch}>
                <label>Branch<select bind:value={batchForm.branch_id} required><option value="">Choose branch</option>{#each branches as branch}<option value={branch.id}>{branch.name}</option>{/each}</select></label>
                <label>Product<select bind:value={batchForm.product_id} required><option value="">Choose product</option>{#each products as product}<option value={product.id}>{product.name} · {product.sku}</option>{/each}</select></label>
                <label>Batch / lot number<input bind:value={batchForm.batch_number} maxlength="100" required placeholder="e.g. LOT-2026-001" /></label>
                <label>Quantity received<input type="number" min="1" max="10000000" step="1" bind:value={batchForm.quantity} required /></label>
                <label>Expiry date (optional)<input type="date" bind:value={batchForm.expiry_date} /></label>
                <label>Notes<input bind:value={batchForm.notes} placeholder="Supplier delivery or storage notes" /></label>
                <button class="btn primary" disabled={busy || !branches.length || !products.length}>Receive tracked batch <span>→</span></button>
              </form>
            </article>
            <article class="panel">
              <div class="panel-heading"><div><h3>Batch & expiry register</h3><p>Tracked lots across your branches, ordered by earliest expiry.</p></div><button class="btn secondary" onclick={loadStockBatches}>↻ Refresh</button></div>
              {#if stockBatches.length}
                <div class="table-wrap"><table><thead><tr><th>Product / SKU</th><th>Branch</th><th>Batch</th><th>Remaining</th><th>Expiry</th></tr></thead><tbody>
                  {#each stockBatches as batch}
                    <tr><td class="strong">{batch.product_name}<small class="sub-cell">{batch.sku}</small></td><td>{branches.find(branch => Number(branch.id) === Number(batch.branch_id))?.name || batch.branch_id}</td><td>{batch.batch_number}</td><td class="right strong">{batch.quantity_remaining}</td><td>{#if batch.expiry_date}{batch.expiry_date}{:else}—{/if}</td></tr>
                  {/each}
                </tbody></table></div>
              {:else}
                <div class="empty-state small"><strong>No tracked batches loaded</strong><p>Refresh to load existing batches, or receive a tracked batch.</p><button class="btn secondary" onclick={loadStockBatches}>Load batches</button></div>
              {/if}
            </article>
          </section>
        {:else if view === 'purchasing'}
          <div class="page-heading"><div><span class="eyebrow">SUPPLIERS & PROCUREMENT</span><h1>Purchasing</h1><p>Create purchase orders, track deliveries and update branch stock from goods received.</p></div><button class="btn secondary" onclick={loadPurchasing}>↻ Refresh purchasing</button></div>
          <section class="content-grid management-grid">
            <article class="panel">
              <div class="panel-heading"><div><h3>{editingSupplierId ? 'Edit supplier' : 'Add supplier'}</h3><p>Keep supplier contacts and tax details in one place.</p></div>{#if editingSupplierId}<button type="button" class="text-button" onclick={resetSupplierForm}>Cancel edit</button>{/if}</div>
              {#if user?.role === 'owner' || user?.role === 'manager'}
                <form class="form-stack compact" onsubmit={createSupplier}>
                  <label>Supplier / company name<input bind:value={supplierForm.name} required maxlength="120" placeholder="e.g. Nairobi Wholesale Ltd" /></label>
                  <div class="field-row"><label>Contact person<input bind:value={supplierForm.contact_name} placeholder="Contact name" /></label><label>Phone<input bind:value={supplierForm.phone} placeholder="+254…" /></label></div>
                  <div class="field-row"><label>Email<input type="email" bind:value={supplierForm.email} placeholder="orders@supplier.co.ke" /></label><label>KRA PIN / Tax number<input bind:value={supplierForm.tax_number} placeholder="Tax number" /></label></div>
                  <label>Address<input bind:value={supplierForm.address} placeholder="Town / address" /></label>
                  <label>Notes<textarea bind:value={supplierForm.notes} rows="2" placeholder="Delivery terms or other notes"></textarea></label>
                  <button class="btn primary" disabled={busy || !supplierForm.name.trim()}>{editingSupplierId ? 'Update supplier →' : 'Save supplier →'}</button>
                </form>
              {:else}<p class="muted">Only owners and managers can manage suppliers.</p>{/if}
            </article>
            <article class="panel">
              <div class="panel-heading"><div><h3>{editingPurchaseOrderId ? 'Edit draft purchase order' : 'New purchase order'}</h3><p>{editingPurchaseOrderId ? 'Update supplier, branch, notes or order lines before submission.' : 'Draft an order for a supplier and destination branch.'}</p></div>{#if editingPurchaseOrderId}<button type="button" class="text-button" onclick={resetPurchaseOrderForm}>Cancel edit</button>{/if}</div>
              {#if user?.role === 'owner' || user?.role === 'manager'}
                <form class="form-stack compact" onsubmit={createPurchaseOrder}>
                  <label>Supplier<select bind:value={purchaseOrderForm.supplier_id} required><option value="">Choose supplier</option>{#each suppliers.filter(item => item.is_active) as supplier}<option value={supplier.id}>{supplier.name}</option>{/each}</select></label>
                  <label>Receive at branch<select bind:value={purchaseOrderForm.branch_id} required><option value="">Choose branch</option>{#each branches as branch}<option value={branch.id}>{branch.name}</option>{/each}</select></label>
                  <div class="purchase-lines-heading purchase-lines-toolbar"><div><strong>Products in this PO</strong><span class="purchase-line-count">{purchaseOrderItems.length} / 200 lines</span><small>Add all the products you need before creating this purchase order.</small></div><div class="table-actions purchase-line-actions"><button type="button" class="text-button" onclick={() => addPurchaseOrderLine(10)} disabled={purchaseOrderItems.length >= 200}>+ Add 10 lines</button><button type="button" class="text-button" onclick={() => addPurchaseOrderLine(1)} disabled={purchaseOrderItems.length >= 200}>+ Add one</button><button type="button" class="text-button" onclick={() => showPurchaseProductForm = !showPurchaseProductForm}>＋ New product</button></div></div>
                  {#if showPurchaseProductForm}
                    <div class="purchase-line purchase-quick-product">
                      <div class="panel-heading"><div><strong>Add a new catalogue product</strong><p>Save it without leaving this purchase order. It will be inserted into the order automatically.</p></div><button type="button" class="text-button" onclick={() => showPurchaseProductForm = false}>Close</button></div>
                      <label>Product name<input bind:value={purchaseProductForm.name} maxlength="160" placeholder="e.g. Maize flour 2kg" required /></label>
                      <div class="field-row">
                        <label>SKU<input bind:value={purchaseProductForm.sku} maxlength="80" placeholder="e.g. MF-002" required /></label>
                        <label>Barcode (optional)<input bind:value={purchaseProductForm.barcode} maxlength="100" placeholder="EAN / UPC / Code 128" /></label>
                        <label>Category<input bind:value={purchaseProductForm.category} maxlength="80" placeholder="e.g. Flour" /></label>
                      </div>
                      <div class="field-row">
                        <label>Purchase cost (KES)<input type="number" min="0" step="0.01" bind:value={purchaseProductForm.cost_price} required /></label>
                        <label>Selling price (KES)<input type="number" min="0" step="0.01" bind:value={purchaseProductForm.unit_price} required /></label>
                      </div>
                      <label>Low-stock alert quantity<input type="number" min="0" max="10000000" step="1" bind:value={purchaseProductForm.reorder_level} /></label>
                      <button type="button" class="btn secondary" onclick={createPurchaseProduct} disabled={busy || !purchaseProductForm.name.trim() || !purchaseProductForm.sku.trim() || purchaseProductForm.cost_price === '' || purchaseProductForm.unit_price === ''}>Save product & add to order →</button>
                    </div>
                  {/if}
                  {#each purchaseOrderItems as line, i}
                    <div class="purchase-line">
                      <label>Product<select bind:value={line.product_id} required><option value="">Choose product</option>{#each products as product}<option value={product.id}>{product.name} · {product.sku}</option>{/each}</select></label>
                      <div class="field-row"><label>Quantity<input type="number" min="1" max="10000000" step="1" bind:value={line.quantity} required /></label><label>Unit cost (KES)<input type="number" min="0" step="0.01" bind:value={line.unit_cost} required /></label></div>
                      {#if purchaseOrderItems.length > 1}<button type="button" class="text-button danger-text" onclick={() => removePurchaseOrderLine(i)}>Remove item</button>{/if}
                    </div>
                  {/each}
                  <label>Order notes (optional)<textarea bind:value={purchaseOrderForm.notes} rows="2" placeholder="Delivery date, terms or reference"></textarea></label>
                  <div class="purchase-order-submit"><span>{purchaseOrderItems.filter(line => line.product_id && Number(line.quantity) > 0 && line.unit_cost !== '').length} of {purchaseOrderItems.length} lines ready</span><button class="btn primary" disabled={busy || !purchaseOrderForm.supplier_id || !purchaseOrderForm.branch_id || !suppliers.some(item => item.is_active && String(item.id) === String(purchaseOrderForm.supplier_id)) || !branches.length || !products.length || purchaseOrderItems.some(line => !line.product_id || Number(line.quantity) < 1 || line.unit_cost === '')}>{editingPurchaseOrderId ? 'Save draft changes' : 'Create draft PO'} ({purchaseOrderItems.length} products) →</button></div>
                </form>
              {:else}<p class="muted">Only owners and managers can create purchase orders.</p>{/if}
            </article>
          </section>
          <section class="panel">
            <div class="panel-heading"><div><h3>Supplier directory</h3><p>{suppliers.length} suppliers recorded</p></div></div>
            {#if suppliers.length}
              <div class="table-wrap"><table><thead><tr><th>Supplier</th><th>Contact</th><th>Phone / email</th><th>Status</th><th>Actions</th></tr></thead><tbody>
                {#each suppliers as supplier}<tr><td class="strong">{supplier.name}<small class="sub-cell">{supplier.tax_number || 'No tax number'}</small></td><td>{supplier.contact_name || '—'}</td><td>{supplier.phone || '—'}<small class="sub-cell">{supplier.email || ''}</small></td><td><span class="status-pill">{supplier.is_active ? 'Active' : 'Inactive'}</span></td><td><div class="table-actions">{#if user?.role === 'owner' || user?.role === 'manager'}<button class="text-button" disabled={busy} onclick={() => editSupplier(supplier)}>Edit</button><button class="text-button" disabled={busy} onclick={() => toggleSupplierStatus(supplier)}>{supplier.is_active ? 'Deactivate' : 'Reactivate'}</button>{:else}—{/if}</div></td></tr>{/each}
              </tbody></table></div>
            {:else}<div class="empty-state small"><strong>No suppliers yet</strong><p>Add a supplier before creating a purchase order.</p></div>{/if}
          </section>
          <section class="metric-grid purchase-metrics">
            <article class="metric-card"><div class="metric-top">Awaiting delivery<span class="metric-icon orange">◷</span></div><strong>{purchaseOrderMetrics.open}</strong><small>Orders awaiting or part-way through receiving</small></article>
            <article class="metric-card"><div class="metric-top">Draft orders<span class="metric-icon violet">▤</span></div><strong>{purchaseOrderMetrics.drafts}</strong><small>Not yet submitted to suppliers</small></article>
            <article class="metric-card"><div class="metric-top">Fully received<span class="metric-icon green">✓</span></div><strong>{purchaseOrderMetrics.received}</strong><small>Completed deliveries</small></article>
            <article class="metric-card"><div class="metric-top">Order value<span class="metric-icon blue">KES</span></div><strong>{money(purchaseOrderMetrics.value)}</strong><small>Excludes cancelled orders</small></article>
          </section>
          <section class="panel">
            <div class="panel-heading"><div><h3>Purchase orders</h3><p>{filteredPurchaseOrders.length} shown of {purchaseOrders.length} orders · Receipts update branch stock automatically.</p></div><button class="btn secondary" onclick={loadPurchasing}>↻ Refresh</button></div>
            <div class="purchase-filters"><input aria-label="Search purchase orders" bind:value={purchaseOrderSearch} placeholder="Search order, supplier or branch" /><select aria-label="Filter purchase order status" bind:value={purchaseOrderStatus}><option value="all">All statuses</option><option value="draft">Draft</option><option value="ordered">Ordered</option><option value="partially_received">Partially received</option><option value="received">Received</option><option value="cancelled">Cancelled</option></select></div>
            {#if receivingOrder}
              <div class="receive-panel">
                <div class="panel-heading"><div><h3>Record delivery · {receivingOrder.order_number}</h3><p>{receivingOrder.supplier_name} · Delivering to {receivingOrder.branch_name}. Enter only the quantities physically received now.</p></div><button class="text-button" type="button" onclick={() => receivingOrder = null}>Close</button></div>
                <div class="table-wrap"><table><thead><tr><th>Product</th><th class="right">Outstanding</th><th class="right">Receive now</th></tr></thead><tbody>
                  {#each receivingOrder.items as item}<tr><td class="strong">{item.product_name}<small class="sub-cell">{item.sku}</small></td><td class="right">{item.quantity_ordered - item.quantity_received}</td><td class="right"><input class="receive-quantity" aria-label="Quantity received" type="number" min="0" max={item.quantity_ordered - item.quantity_received} step="1" bind:value={receiveQuantities[item.id]} /></td></tr>{/each}
                </tbody></table></div>
                <div class="receive-actions"><span class="muted">Leave a line at 0 if it was not delivered.</span><button class="btn primary" disabled={busy || !receivingOrder.items.some(item => Number(receiveQuantities[item.id] || 0) > 0 && Number(receiveQuantities[item.id]) <= item.quantity_ordered - item.quantity_received)} onclick={receivePurchaseOrder}>Save goods received →</button></div>
              </div>
            {/if}
            {#if filteredPurchaseOrders.length}
              <div class="table-wrap"><table><thead><tr><th>Order</th><th>Supplier / branch</th><th>Items</th><th class="right">Subtotal</th><th>Status</th><th>Actions</th></tr></thead><tbody>
                {#each filteredPurchaseOrders as order}<tr><td class="strong">{order.order_number}<small class="sub-cell">{dateLabel(order.created_at)}</small></td><td>{order.supplier_name}<small class="sub-cell">{order.branch_name}</small></td><td>{#each order.items as item}<div>{item.product_name} · {item.quantity_received}/{item.quantity_ordered}</div>{/each}</td><td class="right strong">{money(order.subtotal)}</td><td><span class:warning={order.status === 'partially_received' || order.status === 'ordered'} class:muted-status={order.status === 'draft' || order.status === 'cancelled'} class="status-pill">{order.status.replace('_',' ')}</span></td><td><div class="table-actions">{#if order.status === 'draft'}<button class="text-button" disabled={busy} onclick={() => editDraftPurchaseOrder(order)}>Edit</button><button class="text-button" disabled={busy} onclick={() => submitPurchaseOrder(order.id)}>Submit</button><button class="text-button danger-text" disabled={busy} onclick={() => cancelPurchaseOrder(order.id)}>Cancel</button>{:else if order.status === 'ordered' || order.status === 'partially_received'}<button class="text-button" disabled={busy} onclick={() => beginReceivePurchaseOrder(order)}>Record delivery</button>{:else}—{/if}</div></td></tr>{/each}
              </tbody></table></div>
            {:else}<div class="empty-state small"><strong>{purchaseOrders.length ? 'No matching orders' : 'No purchase orders yet'}</strong><p>{purchaseOrders.length ? 'Try a different search or status filter.' : 'Create a draft order to begin tracking supplier deliveries.'}</p></div>{/if}
          </section>
        {:else if view === 'stocktakes'}
          <div class="page-heading"><div><span class="eyebrow">INVENTORY ACCURACY</span><h1>Physical stocktake</h1><p>Count what is physically on your shelves and reconcile the ledger with a traceable adjustment.</p></div><button class="btn secondary" onclick={loadStocktakes}>↻ Refresh stocktakes</button></div>
          <section class="panel">
            <div class="panel-heading"><div><h3>Start a stocktake</h3><p>Counts are prefilled from the current system balance. Edit the counted quantities after physically checking stock.</p></div></div>
            {#if user?.role === 'owner' || user?.role === 'manager'}
            <form class="form-stack compact" onsubmit={createStocktake}>
              <div class="field-row"><label>Branch<select bind:value={stocktakeForm.branch_id} required onchange={prepareStocktakeCounts}><option value="">Choose branch</option>{#each branches as branch}<option value={branch.id}>{branch.name}</option>{/each}</select></label><label>Notes<input bind:value={stocktakeForm.notes} placeholder="Monthly count, audit, etc." /></label></div>
              {#if stocktakeCounts.length}
                <div class="table-wrap"><table><thead><tr><th>Product</th><th>SKU</th><th class="right">System quantity</th><th class="right">Physical count</th></tr></thead><tbody>
                  {#each stocktakeCounts as line, i}<tr><td class="strong">{line.name}</td><td><code>{line.sku}</code></td><td class="right">{line.expected}</td><td class="right"><input aria-label={`Physical count for ${line.name}`} type="number" min="0" max="10000000" step="1" bind:value={stocktakeCounts[i].counted_quantity} /></td></tr>{/each}
                </tbody></table></div>
              {:else}<div class="empty-state small"><strong>No products to count</strong><p>Add products before starting a stocktake.</p></div>{/if}
              <button class="btn primary" disabled={busy || !stocktakeForm.branch_id || !stocktakeCounts.length}>Save stocktake draft →</button>
            </form>
              {:else}<p class="muted">Only owners and managers can create stocktakes and apply inventory adjustments.</p>{/if}
          </section>
          <section class="panel">
            <div class="panel-heading"><div><h3>Stocktake history</h3><p>{stocktakes.length} counts recorded. Applying a draft reconciles quantities and records the variance in the stock ledger.</p></div></div>
            {#if stocktakes.length}
              <div class="table-wrap"><table><thead><tr><th>Count</th><th>Branch</th><th>Products</th><th>Variance</th><th>Status</th><th>Actions</th></tr></thead><tbody>
                {#each stocktakes as count}<tr><td class="strong">{count.count_number}<small class="sub-cell">{dateLabel(count.created_at)}</small></td><td>{count.branch_name}</td><td>{count.items.length}</td><td>{count.items.filter(item => item.variance !== 0).length} differences</td><td><span class="status-pill">{count.status}</span></td><td><div class="table-actions">{#if count.status === 'draft' && (user?.role === 'owner' || user?.role === 'manager')}<button class="text-button" disabled={busy} onclick={() => applyStocktake(count.id)}>Apply count</button><button class="text-button danger-text" disabled={busy} onclick={() => cancelStocktake(count.id)}>Cancel</button>{:else if count.status === 'draft'}Manager approval required{:else}—{/if}</div></td></tr>{/each}
              </tbody></table></div>
            {:else}<div class="empty-state small"><strong>No stocktakes yet</strong><p>Start a physical count to reconcile your inventory.</p></div>{/if}
          </section>
        {:else if view === 'pos'}
          <div class="page-heading pos-page-heading"><div><span class="eyebrow">CHECKOUT</span><h1>Point of Sale</h1><p>Search for a product, add it to the cart and take payment.</p></div><span class:pos-ready={!!posShift} class="status-pill">{posShift ? 'Ready to sell' : 'Open shift to start'}</span></div>
          {#if !posShift}
            <section class="panel pos-shift-start">
              <div><strong>Start selling</strong><p>Choose your branch and enter the cash float for this shift.</p></div>
              <form class="shift-form" onsubmit={startCashierShift}>
                <label>Branch<select bind:value={posBranchId} required><option value="">Choose branch</option>{#each branches as branch}<option value={branch.id}>{branch.name}</option>{/each}</select></label>
                <label>Opening cash (KES)<input type="number" min="0" step="0.01" bind:value={shiftFloat} required /></label>
                <button class="btn primary" disabled={busy || !branches.length}>Open shift</button>
              </form>
            </section>
          {:else}
            <div class="pos-active-shift"><span><i class="live-dot"></i> Selling at <strong>{branches.find(branch => Number(branch.id) === Number(posShift.branch_id))?.name || 'Selected branch'}</strong></span><button class="text-button" onclick={() => view = 'reports'}>Shift summary & close →</button></div>
          {/if}
          <section class="pos-layout">
            <article class="panel pos-catalogue">
              <div class="panel-heading"><div><h3>Products</h3><p>Select a product to add it to the cart.</p></div><span class="count-badge">{products.length} items</span></div>
              <form class="barcode-form" onsubmit={addBarcodeProduct}><input bind:value={posBarcode} placeholder="Scan barcode or enter product SKU…" aria-label="Barcode or SKU" /><button class="btn secondary" disabled={!posShift}>Add item</button><button type="button" class="btn secondary" onclick={scanProductBarcode} disabled={!posShift || busy}>⌗ Scan barcode</button></form>
              <div class="pos-filters"><input bind:value={posSearch} placeholder="Search products by name or SKU…" aria-label="Search products" /><select bind:value={posCategory} aria-label="Filter by category"><option value="all">All categories</option>{#each posCategories as category}<option value={category}>{category}</option>{/each}</select></div>
              <div class="pos-results-count">Showing {filteredPosProducts.length} of {products.length} products</div>
              <div class="pos-products">
                {#each filteredPosProducts as product}
                  <button class="pos-product" onclick={() => addToCart(product)} disabled={!posShift || availableFor(product.id) <= 0}>
                    <span class="pos-product-icon">{product.name.slice(0,1).toUpperCase()}</span><strong>{product.name}</strong><small>{product.sku}</small><b>{money(product.unit_price)}</b><em>{availableFor(product.id)} available</em>
                  </button>
                {/each}
                {#if !filteredPosProducts.length}<div class="empty-state small"><strong>No matching products</strong><p>Try another product name, SKU or category.</p></div>{/if}
              </div>
            </article>
            <article class="panel pos-checkout">
              <div class="panel-heading"><div><h3>Cart</h3><p>{posCart.reduce((sum, line) => sum + line.quantity, 0)} items</p></div><button class="text-button danger-text" onclick={() => { posCart = []; cashReceived = ''; }} disabled={!posCart.length}>Clear cart</button></div>
              <details class="pos-optional-customer">
                <summary>Add customer (optional)</summary>
                <label class="pos-customer">Customer<select bind:value={posCustomerId}><option value="">Walk-in customer</option>{#each customers.filter(item => item.is_active) as customer}<option value={customer.id}>{customer.name} · {customer.phone || customer.email || 'Customer'}</option>{/each}</select></label>
              </details>
              {#if posCart.length}
                <div class="cart-lines">
                  {#each posCart as line}
                    <div class="cart-line"><div><strong>{line.name}</strong><small>{line.sku} · {money(line.unit_price)} each</small></div><div class="quantity-control"><button type="button" aria-label={`Decrease ${line.name} quantity`} onclick={() => updateCartQuantity(line.product_id, line.quantity - 1)} disabled={busy}>−</button><input aria-label={`Quantity for ${line.name}`} type="number" min="1" max={availableFor(line.product_id)} value={line.quantity} onchange={event => updateCartQuantity(line.product_id, event.currentTarget.value)} /><button type="button" aria-label={`Increase ${line.name} quantity`} onclick={() => updateCartQuantity(line.product_id, line.quantity + 1)} disabled={busy || line.quantity >= availableFor(line.product_id)}>＋</button></div><b>{money(line.unit_price * line.quantity)}</b><button class="text-button danger-text" aria-label="Remove item" onclick={() => { posCart = posCart.filter(item => item.product_id !== line.product_id); if (!posCart.length) cashReceived = ''; }}>×</button></div>
                  {/each}
                </div>
              {:else}
                <div class="empty-state small"><span>▣</span><strong>Your cart is empty</strong><p>Select products or scan a barcode to begin.</p></div>
              {/if}
              <div class="pos-total"><span>Order total</span><strong>{money(posTotal)}</strong></div>
              <form class="payment-form simple-payment" onsubmit={checkoutPOS}>
                <div class="payment-heading"><strong>Payment</strong><strong>{money(posTotal)}</strong></div>
                <label>Payment method
                  <select value={posPayments[0]?.method || 'cash'} onchange={event => { posPayments = [{ method: event.currentTarget.value, amount: '', reference: '', intentId: '', status: '' }]; cashReceived = ''; }}>
                    <option value="cash">Cash</option>
                    <option value="mpesa" disabled={!paymentConfig.mpesa_available}>M-Pesa{paymentConfig.mpesa_available ? '' : ' (not configured)'}</option>
                  </select>
                </label>
                {#if posPayments[0]?.method === 'mpesa'}
                  <label>Customer phone number<input type="tel" bind:value={mpesaPhone} placeholder="07XXXXXXXX" autocomplete="tel" required /></label>
                  <div class="payment-provider-actions"><button type="button" class="btn secondary" onclick={() => startMpesaPayment(0)} disabled={busy || !posCart.length || posPayments[0]?.status === 'pending'}>Send M-Pesa prompt</button>
                    {#if posPayments[0]?.intentId}<button type="button" class="btn secondary" onclick={() => checkProviderPayment(0)} disabled={busy}>Check status</button><span class="status-pill">{posPayments[0].status}</span>{/if}</div>
                {:else if posPayments[0]?.method === 'card'}
                  <div class="payment-provider-actions"><button type="button" class="btn secondary" onclick={() => startCardPayment(0)} disabled={busy || !posCart.length || posPayments[0]?.status === 'pending'}>Start card payment</button>
                    {#if posPayments[0]?.intentId}<button type="button" class="btn secondary" onclick={() => checkProviderPayment(0)} disabled={busy}>Check status</button><span class="status-pill">{posPayments[0].status}</span>{/if}</div>
                {:else}
                  <label>Cash received (KES)<input type="number" min={posTotal.toFixed(2)} step="0.01" bind:value={cashReceived} placeholder={posTotal.toFixed(2)} required disabled={!posCart.length} /></label>
                  <div class="cash-change"><span>Change</span><strong>{money(Math.max(0, Number(cashReceived || 0) - posTotal))}</strong></div>
                {/if}
                <button class="btn primary full" disabled={busy || !posShift || !posCart.length || (posPayments[0]?.method === 'cash' && (!cashReceived || Number(cashReceived) + 0.0001 < posTotal)) || (posPayments[0]?.method !== 'cash' && posPayments[0]?.status !== 'paid')}>Complete sale · {money(posTotal)} <span>→</span></button>
              </form>
            </article>
          </section>
          {#if lastReceipt}
            <section class="panel receipt-panel" id="pos-receipt">
              <div class="receipt-brand"><strong>{user?.business_name || 'INVENTRA'}</strong><span>SALES RECEIPT</span></div>
              <div class="receipt-head"><div><span class="eyebrow">RECEIPT #{lastReceipt.id}</span><h3>Sale #{lastReceipt.id}</h3><p>{lastReceipt.created_at ? new Date(lastReceipt.created_at).toLocaleString('en-KE') : 'Just now'}</p><p>{branches.find(branch => Number(branch.id) === Number(lastReceipt.branch_id || posBranchId))?.name || 'Business branch'} · {lastReceipt.customer || 'Walk-in customer'}</p><p>Served by {user?.full_name || user?.email || 'Cashier'}</p></div><div class="receipt-actions"><button class="btn secondary" onclick={printReceipt}>Print receipt</button><button class="btn secondary" onclick={shareReceipt}>Share receipt</button></div></div>
              <div class="receipt-columns"><span>Item</span><span>Qty</span><span>Unit</span><span>Total</span></div>
              {#each lastReceipt.receiptLines as line}<div class="receipt-item"><span>{line.name}<small>{line.sku || ''}</small></span><span>{line.quantity}</span><span>{money(line.unit_price)}</span><strong>{money(line.unit_price * line.quantity)}</strong></div>{/each}
              <div class="receipt-total"><span>Total paid</span><strong>{money(lastReceipt.total)}</strong></div>
              {#if lastReceipt.cashReceived > 0}
                {#if lastReceipt.historical}<div class="receipt-line"><span>Cash payment recorded</span><strong>{money(lastReceipt.cashReceived)}</strong></div><div class="receipt-line"><span>Change due</span><strong>Not recorded</strong></div>{:else}<div class="receipt-line"><span>Cash received</span><strong>{money(lastReceipt.cashReceived)}</strong></div><div class="receipt-line"><span>Change due</span><strong>{money(lastReceipt.changeDue)}</strong></div>{/if}
              {/if}
              <p class="payment-hint">Payment: {lastReceipt.payments?.map(payment => payment.method.toUpperCase() + ' ' + money(payment.amount) + (payment.reference ? ` · Ref ${payment.reference}` : '')).join(' · ') || 'CASH'}</p>
              <div class="receipt-foot">Thank you for shopping with us. Please keep this receipt for your records.</div>
            </section>
          {/if}
        {:else if view === 'finance'}
          <div class="page-heading"><div><span class="eyebrow">FINANCIAL CONTROL</span><h1>Business finances</h1><p>Track operating expenses and understand gross and net profit from recorded sales.</p></div><div class="top-actions"><button class="btn secondary" onclick={() => downloadCSV('expenses')}>Export expenses ↓</button><button class="btn secondary" onclick={loadFinance}>↻ Refresh finances</button></div></div>
          <section class="metric-grid report-metrics">
            <article class="metric-card"><div class="metric-top"><span>Revenue</span><span class="metric-icon green">↗</span></div><strong>{money(financialSummary.revenue)}</strong><small>{financialSummary.orders} completed sales</small></article>
            <article class="metric-card"><div class="metric-top"><span>Cost of goods</span><span class="metric-icon blue">▦</span></div><strong>{money(financialSummary.cost_of_goods)}</strong><small>Recorded product costs</small></article>
            <article class="metric-card"><div class="metric-top"><span>Gross profit</span><span class="metric-icon violet">◈</span></div><strong>{money(financialSummary.gross_profit)}</strong><small>Revenue less cost of goods</small></article>
            <article class="metric-card"><div class="metric-top"><span>Net profit</span><span class="metric-icon orange">∑</span></div><strong>{money(financialSummary.net_profit)}</strong><small>After {money(financialSummary.expenses)} in expenses</small></article>
          </section>
          <section class="content-grid management-grid">
            <article class="panel">
              <div class="panel-heading"><div><h3>Record an expense</h3><p>Capture rent, utilities, transport, salaries and other operating costs.</p></div></div>
              {#if user?.role === 'owner' || user?.role === 'manager'}
                <form class="form-stack compact" onsubmit={createExpense}>
                  <div class="field-row"><label>Category<select bind:value={expenseForm.category}><option>Rent</option><option>Utilities</option><option>Transport</option><option>Salaries</option><option>Marketing</option><option>Repairs</option><option>Supplies</option><option>Taxes</option><option>Other</option></select></label><label>Amount (KES)<input type="number" min="0.01" step="0.01" bind:value={expenseForm.amount} required /></label></div>
                  <label>Description<input bind:value={expenseForm.description} required maxlength="500" placeholder="What was this expense for?" /></label>
                  <div class="field-row"><label>Branch (optional)<select bind:value={expenseForm.branch_id}><option value="">Business-wide</option>{#each branches as branch}<option value={branch.id}>{branch.name}</option>{/each}</select></label><label>Date<input type="date" bind:value={expenseForm.spent_at} required /></label></div>
                  <button class="btn primary" disabled={busy}>Save expense →</button>
                </form>
              {:else}<p class="muted">Only owners and managers can record or void expenses.</p>{/if}
            </article>
            <article class="panel">
              <div class="panel-heading"><div><h3>Expense summary</h3><p>{financialSummary.expense_count} active expenses in the selected reporting period.</p></div></div>
              <div class="rank-list"><div class="rank-item"><span class="rank-number">01</span><div class="rank-copy"><strong>Operating expenses</strong><small>Not voided</small></div><b>{money(financialSummary.expenses)}</b></div><div class="rank-item"><span class="rank-number">02</span><div class="rank-copy"><strong>Net profit</strong><small>Gross profit less expenses</small></div><b>{money(financialSummary.net_profit)}</b></div><div class="rank-item"><span class="rank-number">03</span><div class="rank-copy"><strong>Customer refunds</strong><small>Recorded sales returns</small></div><b>{money(financialSummary.refunds)}</b></div></div>
            </article>
          </section>
          <section class="panel">
            <div class="panel-heading"><div><h3>Expense ledger</h3><p>Latest recorded business expenses.</p></div></div>
            {#if expenses.length}
              <div class="table-wrap"><table><thead><tr><th>Date</th><th>Category / description</th><th>Branch</th><th class="right">Amount</th><th>Status</th><th></th></tr></thead><tbody>
                {#each expenses as expense}<tr><td>{dateLabel(expense.spent_at)}</td><td class="strong">{expense.category}<small class="sub-cell">{expense.description}</small></td><td>{expense.branch_name || 'Business-wide'}</td><td class="right strong">{money(expense.amount)}</td><td><span class="status-pill">{expense.voided_at ? 'Voided' : 'Active'}</span></td><td>{#if !expense.voided_at && (user?.role === 'owner' || user?.role === 'manager')}<button class="text-button danger-text" disabled={busy} onclick={() => voidExpense(expense.id)}>Void</button>{/if}</td></tr>{/each}
              </tbody></table></div>
            {:else}<div class="empty-state small"><strong>No expenses recorded</strong><p>Expenses will appear here after you add them.</p></div>{/if}
          </section>
        {:else if view === 'customers'}
          <div class="page-heading"><div><span class="eyebrow">CUSTOMER RELATIONSHIPS</span><h1>Customers</h1><p>Keep customer details, purchase history and lifetime sales in one place.</p></div><button class="btn secondary" onclick={refreshData}>↻ Refresh customers</button></div>
          <section class="content-grid management-grid">
            <article class="panel">
              <div class="panel-heading"><div><h3>Add customer</h3><p>Create a profile for repeat customers and business accounts.</p></div></div>
              {#if user?.role === 'owner' || user?.role === 'manager'}
                <form class="form-stack compact" onsubmit={createCustomer}>
                  <label>Customer name<input bind:value={customerForm.name} required maxlength="120" placeholder="Full name or business" /></label>
                  <div class="field-row"><label>Phone<input bind:value={customerForm.phone} placeholder="+254…" /></label><label>Email<input type="email" bind:value={customerForm.email} placeholder="customer@example.com" /></label></div>
                  <label>Address<input bind:value={customerForm.address} placeholder="Town / address" /></label>
                  <label>KRA PIN / Tax number<input bind:value={customerForm.tax_number} placeholder="Optional tax number" /></label>
                  <label>Notes<textarea bind:value={customerForm.notes} rows="2" placeholder="Customer preferences or notes"></textarea></label>
                  <button class="btn primary" disabled={busy}>Save customer →</button>
                </form>
              {:else}<p class="muted">Only owners and managers can create customer profiles.</p>{/if}
            </article>
            <article class="panel">
              <div class="panel-heading"><div><h3>Customer directory</h3><p>{customers.length} customer profiles</p></div></div>
              {#if customers.length}
                <div class="table-wrap"><table><thead><tr><th>Customer</th><th>Contact</th><th class="right">Sales</th><th class="right">Lifetime spend</th><th></th></tr></thead><tbody>
                  {#each customers as customer}<tr><td class="strong">{customer.name}<small class="sub-cell">{customer.tax_number || 'Customer'}</small></td><td>{customer.phone || '—'}<small class="sub-cell">{customer.email || ''}</small></td><td class="right">{customer.sales_count}</td><td class="right strong">{money(customer.total_spent)}</td><td><button class="text-button" onclick={() => loadCustomerSales(customer)}>History</button></td></tr>{/each}
                </tbody></table></div>
              {:else}<div class="empty-state small"><strong>No customers yet</strong><p>Add a customer profile to begin tracking repeat business.</p></div>{/if}
            </article>
          </section>
          {#if activeCustomer}
            <section class="panel">
              <div class="panel-heading"><div><h3>{activeCustomer.name} · Purchase history</h3><p>{customerSales.length} transactions associated with this customer.</p></div><button class="text-button" onclick={() => { activeCustomer = null; customerSales = []; }}>Close</button></div>
              {#if customerSales.length}
                <div class="table-wrap"><table><thead><tr><th>Sale</th><th>Date</th><th class="right">Total</th><th>Status</th></tr></thead><tbody>{#each customerSales as sale}<tr><td class="strong">#{sale.id}</td><td>{dateLabel(sale.created_at)}</td><td class="right strong">{money(sale.total)}</td><td><span class="status-pill">{sale.status}</span></td></tr>{/each}</tbody></table></div>
              {:else}<div class="empty-state small"><strong>No linked purchases</strong><p>Sales made using this customer profile will appear here.</p></div>{/if}
            </section>
          {/if}
        {:else if view === 'sales'}
          <div class="page-heading"><div><span class="eyebrow">REVENUE</span><h1>Sales</h1><p>Record transactions and keep sales history accurate.</p></div><button class="btn secondary" onclick={() => downloadCSV('sales')}>Export sales CSV ↓</button></div>
          <section class="content-grid management-grid">
            <article class="panel"><div class="panel-heading"><div><h3>Record a sale</h3><p>Stock is deducted automatically after a successful sale</p></div></div><form class="form-stack compact" onsubmit={createSale}><label>Branch<select bind:value={saleForm.branch_id} required><option value="">Choose branch</option>{#each branches as branch}<option value={branch.id}>{branch.name}</option>{/each}</select></label><label>Product<select bind:value={saleForm.product_id} required><option value="">Choose product</option>{#each products as product}<option value={product.id}>{product.name} · {product.sku}</option>{/each}</select></label><div class="field-row"><label>Quantity<input type="number" min="1" step="1" bind:value={saleForm.quantity} required /></label><label>Customer profile (optional)<select bind:value={saleForm.customer_id}><option value="">Walk-in / unregistered</option>{#each customers.filter(item => item.is_active) as customer}<option value={customer.id}>{customer.name}</option>{/each}</select></label></div><button class="btn primary" disabled={busy || !branches.length || !products.length}>Complete sale <span>→</span></button></form></article>
            <article class="panel"><div class="panel-heading"><div><h3>Recent transactions</h3><p>Latest 10 sales</p></div></div>{#if sales.length}<div class="table-wrap"><table><thead><tr><th>Sale</th><th>Date</th><th class="right">Total</th><th>Status</th><th></th></tr></thead><tbody>{#each sales as sale}<tr><td class="strong">#{sale.id}<small class="sub-cell">{sale.customer || 'Walk-in'}</small></td><td>{dateLabel(sale.created_at)}</td><td class="right strong">{money(sale.total)}</td><td><span class:muted-status={sale.status === 'voided'} class="status-pill">{sale.status}</span></td><td>{#if sale.status === 'completed' && ['owner', 'manager'].includes(user?.role)}<button class="text-button danger-text" disabled={busy} onclick={() => voidSale(sale.id)}>Void</button>{/if}</td></tr>{/each}</tbody></table></div>{:else}<div class="empty-state small"><strong>No sales yet</strong><p>Completed sales will appear here.</p></div>{/if}</article>
          </section>
          <section class="panel">
            <div class="panel-heading"><div><h3>Process a partial return</h3><p>Record returned items, refund method and whether the goods are put back into stock.</p></div></div>
            {#if user?.role === 'owner' || user?.role === 'manager'}
            <form class="form-stack compact" onsubmit={createSaleReturn}>
              <label>Completed sale<select bind:value={returnForm.sale_id} required onchange={loadSaleReturns}><option value="">Choose sale</option>{#each sales.filter(sale => sale.status === 'completed') as sale}<option value={sale.id}>Sale #{sale.id} · {dateLabel(sale.created_at)} · {money(sale.total)}</option>{/each}</select></label>
              {#if selectedReturnSale?.items?.length}
                <label>Sale item<select bind:value={returnForm.sale_item_id} required>{#each selectedReturnSale.items as item}<option value={item.id}>{products.find(product => product.id === item.product_id)?.name || `Product #${item.product_id}`} · {item.quantity} sold · {money(item.unit_price)}</option>{/each}</select></label>
                <div class="field-row"><label>Quantity to return<input type="number" min="1" max={selectedReturnSale.items.find(item => String(item.id) === String(returnForm.sale_item_id))?.quantity || 1} step="1" bind:value={returnForm.quantity} required /></label><label>Refund method<select bind:value={returnForm.refund_method}><option value="cash">Cash</option><option value="mpesa">M-Pesa</option><option value="card">Card</option></select></label></div>
                <label>Reason<input bind:value={returnForm.reason} required maxlength="500" placeholder="Reason for return" /></label>
                <label class="inline-check"><input type="checkbox" bind:checked={returnForm.restock} /> Put returned goods back into available stock</label>
                <button class="btn primary" disabled={busy}>Record return →</button>
              {:else}<p class="muted">Choose a completed sale to select items for return.</p>{/if}
            </form>
            {:else}<p class="muted">Only owners and managers can process returns and issue refunds.</p>{/if}
            {#if saleReturns.length}
              <div class="table-wrap"><table><thead><tr><th>Return</th><th>Reason</th><th>Items</th><th>Refund</th><th>Restocked</th></tr></thead><tbody>{#each saleReturns as returned}<tr><td class="strong">{returned.return_number}<small class="sub-cell">{dateLabel(returned.created_at)}</small></td><td>{returned.reason}</td><td>{returned.items.map(item => item.product_name + ' × ' + item.quantity).join(', ')}</td><td class="right strong">{money(returned.refund_amount)} · {returned.refund_method}</td><td>{returned.restocked ? 'Yes' : 'No'}</td></tr>{/each}</tbody></table></div>
            {/if}
          </section>
        {:else if view === 'team'}
          <div class="page-heading"><div><span class="eyebrow">BUSINESS ACCESS</span><h1>Team management</h1><p>Add existing Inventra users and control their access to this business.</p></div></div>
          {#if user?.role === 'owner'}
            <section class="content-grid management-grid">
              <article class="panel">
                <div class="panel-heading"><div><h3>Add a team member</h3><p>The person must already have an Inventra account.</p></div></div>
                <form class="form-stack compact" onsubmit={addTeamMember}>
                  <label>Account email<input type="email" bind:value={teamForm.email} required placeholder="person@example.com" /></label>
                  <label>Business role<select bind:value={teamForm.role}><option value="staff">Staff</option><option value="manager">Manager</option></select></label>
                  <button class="btn primary" disabled={busy}>Add member <span>→</span></button>
                </form>
                <p class="muted">Owners cannot be assigned through this form. Only the business owner can manage team membership.</p>
              </article>
              <article class="panel">
                <div class="panel-heading"><div><h3>Business team</h3><p>{teamMembers.length} members</p></div><button class="text-button" onclick={loadTeam}>↻ Refresh</button></div>
                {#if teamMembers.length}
                  <div class="team-list">
                    {#each teamMembers as member}
                      <div class="team-member">
                        <span class="avatar">{(member.full_name || member.email).slice(0,1).toUpperCase()}</span>
                        <div class="team-member-copy"><strong>{member.full_name}</strong><small>{member.email}</small></div>
                        {#if member.role === 'owner'}
                          <span class="status-pill">Owner</span>
                        {:else}
                          <select aria-label={`Role for ${member.full_name}`} value={member.role} disabled={busy} onchange={(event) => updateTeamRole(member.user_id, event.currentTarget.value)}><option value="staff">Staff</option><option value="manager">Manager</option></select>
                          <button class="text-button danger-text" disabled={busy} onclick={() => removeTeamMember(member.user_id)}>Remove</button>
                        {/if}
                      </div>
                    {/each}
                  </div>
                {:else}
                  <div class="empty-state small"><strong>No team members yet</strong><p>Add an existing Inventra account to collaborate.</p></div>
                {/if}
              </article>
            </section>
          {/if}
        {:else if view === 'alerts'}
          <div class="page-heading"><div><span class="eyebrow">INVENTORY WATCH</span><h1>Stock alerts</h1><p>Products at or below their branch reorder levels.</p></div><button class="btn secondary" onclick={refreshData}>↻ Refresh alerts</button></div>
          <section class="panel">
            <div class="panel-heading"><div><h3>Low-stock notifications</h3><p>{lowStock.length} products need attention across your branches</p></div></div>
            {#if lowStock.length}
              <div class="table-wrap"><table><thead><tr><th>Product</th><th>Branch</th><th>SKU</th><th>Available</th><th>Reorder at</th><th>Suggested order</th></tr></thead><tbody>
                {#each lowStock as item}
                  <tr><td class="strong">{item.product}</td><td>{item.branch}</td><td><code>{item.sku}</code></td><td><span class="status-pill warning">{item.quantity}</span></td><td>{item.reorder_level}</td><td class="strong">{item.suggested_reorder}</td></tr>
                {/each}
              </tbody></table></div>
            {:else}
              <div class="healthy-state"><span>✓</span><strong>Stock levels look healthy</strong><p>There are no products below their reorder levels right now.</p></div>
            {/if}
          </section>
        {:else if view === 'sessions'}
          <div class="page-heading"><div><span class="eyebrow">ACCOUNT SECURITY</span><h1>Active sessions</h1><p>Review sign-ins for this account and revoke sessions you no longer use.</p></div><button class="btn secondary" onclick={loadSessions}>↻ Refresh sessions</button></div>
          <section class="panel">
            <div class="panel-heading"><div><h3>Your signed-in devices</h3><p>Session details are private to your account and current business.</p></div><span class="count-badge">{sessions.length} active</span></div>
            {#if sessions.length}
              <div class="team-list">
                {#each sessions as session}
                  <div class="team-member">
                    <span class="avatar">⌁</span>
                    <div class="team-member-copy"><strong>Session #{session.id}</strong><small>Started {dateLabel(session.created_at)} · Expires {dateLabel(session.expires_at)}</small></div>
                    {#if session.current}
                      <span class="status-pill">This device</span>
                    {:else}
                      <button class="text-button danger-text" disabled={busy} onclick={() => revokeSession(session.id)}>Revoke</button>
                    {/if}
                  </div>
                {/each}
              </div>
            {:else}
              <div class="empty-state small"><strong>No active sessions found</strong><p>Refresh to check your current sign-in.</p></div>
            {/if}
          </section>
        {:else if view === 'activity'}
          <div class="page-heading"><div><span class="eyebrow">SECURITY & ACCOUNTABILITY</span><h1>Activity log</h1><p>Review changes made in this business.</p></div><button class="btn secondary" onclick={loadAudit}>↻ Refresh activity</button></div>
          <section class="panel">
            <div class="panel-heading"><div><h3>Recent activity</h3><p>Latest 100 recorded state-changing requests</p></div></div>
            {#if auditEvents.length}
              <div class="table-wrap"><table><thead><tr><th>Action</th><th>Method</th><th>Result</th><th>Date</th></tr></thead><tbody>
                {#each auditEvents as event}
                  <tr><td class="strong">{event.action}</td><td><code>{event.method}</code></td><td><span class:muted-status={event.status >= 400} class="status-pill">{event.status}</span></td><td>{dateLabel(event.created_at)}</td></tr>
                {/each}
              </tbody></table></div>
            {:else}
              <div class="empty-state small"><strong>No activity recorded yet</strong><p>Business changes will appear here.</p></div>
            {/if}
          </section>
        {:else if view === 'reports'}
          <section class="panel"><div class="panel-heading"><div><h3>POS performance</h3><p>Daily sales totals and transaction history.</p></div></div>          <section class="pos-day-summary">
            <article><span>Completed sales today</span><strong>{posTodaySales.length}</strong><small>From latest loaded transactions</small></article>
            <article><span>Today's revenue</span><strong>{money(posTodayRevenue)}</strong><small>Completed sales only</small></article>
            <article><span>Cash collected today</span><strong>{money(posTodayCash)}</strong><small>Cash tender recorded on sales</small></article>
            <article><span>Average sale</span><strong>{money(posTodaySales.length ? posTodayRevenue / posTodaySales.length : 0)}</strong><small>Today's completed transactions</small></article>
          </section>
          <section class="panel pos-history-panel">
            <div class="panel-heading"><div><h3>POS transaction history</h3><p>Latest recorded transactions across this business</p></div><span class="count-badge">{sales.length} loaded</span></div>
            <input class="history-search" bind:value={posHistorySearch} placeholder="Search receipt number, customer or status…" aria-label="Search cashier sales history" />
            {#if posHistorySales.length}
              <div class="table-wrap"><table><thead><tr><th>Receipt</th><th>Customer</th><th>Date</th><th>Payment</th><th class="right">Total</th><th>Status</th><th>Action</th></tr></thead><tbody>{#each posHistorySales as sale}<tr><td class="strong">#{sale.id}</td><td>{sale.customer || 'Walk-in'}</td><td>{sale.created_at ? new Date(sale.created_at).toLocaleString('en-KE') : '—'}</td><td>{sale.payment_method || sale.payments?.map(payment => payment.method).join(', ') || '—'}</td><td class="right strong">{money(sale.total)}</td><td><span class:muted-status={sale.status === 'voided'} class="status-pill">{sale.status}</span></td><td><button class="text-button" onclick={() => loadReceipt(sale)} disabled={receiptLoadingId === sale.id || sale.status !== 'completed'}>{receiptLoadingId === sale.id ? 'Loading…' : 'Reprint'}</button></td></tr>{/each}</tbody></table></div>
            {:else}<div class="empty-state small"><strong>No matching sales</strong><p>Try another receipt number or customer name.</p></div>{/if}
          </section>
</section>
          {#if posShift}
            <section class="panel shift-report-panel">
              <div class="panel-heading"><div><h3>Cashier shift</h3><p>Close the current shift and reconcile the cash drawer.</p></div><span class="status-pill">Open</span></div>
              <div class="shift-report-summary">
                <div class="summary-card"><span>Cash sales</span><strong>{money(posShift.cash_sales)}</strong></div>
                <div class="summary-card"><span>M-Pesa</span><strong>{money(posShift.mpesa_sales)}</strong></div>
                <div class="summary-card"><span>Card</span><strong>{money(posShift.card_sales)}</strong></div>
                <div class="summary-card"><span>Expected drawer</span><strong>{money(posShift.expected_cash)}</strong></div>
              </div>
              <form class="shift-close" onsubmit={endCashierShift}>
                <label>Counted cash (KES)<input type="number" min="0" step="0.01" bind:value={shiftClosing} required placeholder="KES" /></label>
                <div class="shift-variance" class:short={shiftCashVariance !== null && shiftCashVariance < -0.009} class:over={shiftCashVariance !== null && shiftCashVariance > 0.009}>{shiftCashVariance === null ? 'Enter drawer count to reconcile' : shiftCashVariance > 0.009 ? 'Over by ' + money(shiftCashVariance) : shiftCashVariance < -0.009 ? 'Short by ' + money(Math.abs(shiftCashVariance)) : 'Drawer balances'}</div>
                <button class="btn secondary" disabled={busy || shiftClosing === ''}>Close shift</button>
              </form>
            </section>
          {:else if lastClosedShift}
            <section class="panel shift-report-panel"><div class="panel-heading"><div><h3>Last closed shift</h3><p>Shift #{lastClosedShift.id} · {lastClosedShiftReport?.transaction_count || 0} transactions</p></div><span class="status-pill">Closed</span></div>
              <div class="shift-report-summary"><div class="summary-card"><span>Cash sales</span><strong>{money(lastClosedShift.cash_sales)}</strong></div><div class="summary-card"><span>M-Pesa</span><strong>{money(lastClosedShift.mpesa_sales)}</strong></div><div class="summary-card"><span>Card</span><strong>{money(lastClosedShift.card_sales)}</strong></div><div class="summary-card"><span>Cash variance</span><strong>{money(lastClosedShift.cash_difference || 0)}</strong></div></div>
            </section>
          {/if}
          <div class="page-heading"><div><span class="eyebrow">BUSINESS PERFORMANCE</span><h1>Reports</h1><p>Understand revenue, profit and inventory health.</p></div><button class="btn secondary" onclick={refreshData}>↻ Refresh reports</button></div>
          <section class="metric-grid report-metrics"><article class="metric-card"><div class="metric-top"><span>Revenue</span><span class="metric-icon green">↗</span></div><strong>{money(summary.totals?.revenue)}</strong><small>Completed sales in date range</small></article><article class="metric-card"><div class="metric-top"><span>Gross profit</span><span class="metric-icon violet">◈</span></div><strong>{money(summary.totals?.profit)}</strong><small>Revenue less recorded cost</small></article><article class="metric-card"><div class="metric-top"><span>Orders</span><span class="metric-icon blue">▤</span></div><strong>{summary.totals?.orders || 0}</strong><small>Completed transactions</small></article><article class="metric-card"><div class="metric-top"><span>Average order</span><span class="metric-icon orange">∅</span></div><strong>{money(summary.totals?.avg_order_value)}</strong><small>Average transaction value</small></article></section>
          <section class="content-grid"><article class="panel"><div class="panel-heading"><div><h3>Top products</h3><p>Ranked by revenue</p></div></div>{#if topProducts.length}<div class="rank-list">{#each topProducts as item, i}<div class="rank-item"><span class="rank-number">{String(i+1).padStart(2,'0')}</span><div class="rank-copy"><strong>{item.name}</strong><small>{item.units_sold} units · {item.sku}</small></div><b>{money(item.revenue)}</b></div>{/each}</div>{:else}<div class="empty-state small"><strong>No sales data yet</strong><p>Top products appear after sales are recorded.</p></div>{/if}</article><article class="panel"><div class="panel-heading"><div><h3>Low-stock report</h3><p>Replenishment suggestions</p></div></div>{#if lowStock.length}<div class="attention-list">{#each lowStock as item}<div class="attention-item"><span class="product-avatar">{item.product?.slice(0,1) || 'P'}</span><div class="attention-copy"><strong>{item.product}</strong><small>{item.branch} · Suggested +{item.suggested_reorder}</small></div><span class="quantity-warning">{item.quantity} left</span></div>{/each}</div>{:else}<div class="healthy-state"><span>✓</span><strong>Stock is healthy</strong><p>No reorder alerts at this time.</p></div>{/if}</article></section>
        {/if}
        {#if desktopScannerOpen}
          <div class="scanner-backdrop" role="presentation" onclick={(event) => { if (event.target === event.currentTarget) stopDesktopBarcodeScanner(); }}>
            <section class="scanner-dialog" role="dialog" aria-modal="true" aria-labelledby="desktop-scanner-title">
              <div class="panel-heading"><div><h3 id="desktop-scanner-title">Scan product barcode</h3><p>Point your desktop camera at the product barcode.</p></div><button class="btn secondary" type="button" onclick={stopDesktopBarcodeScanner}>Close</button></div>
              <video bind:this={desktopVideo} class="scanner-video" autoplay playsinline muted></video>
              <p class="scanner-hint">Keep the barcode inside the camera view. Scanning will add the matching product to your cart.</p>
            </section>
          </div>
        {/if}
        {#if loading}<div class="loading-line"><span></span>Updating business data…</div>{/if}
        <footer class="page-footer"><span>Inventra · Business Dashboard</span><span>Developed by <strong>Nabibia Systems</strong></span></footer>
      </div>
    </main>
  </div>
{/if}
