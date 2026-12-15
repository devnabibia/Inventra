import { mount } from 'svelte';
import App from './App.svelte';
import './app.css';

mount(App, { target: document.getElementById('app') });

// Register the app-shell worker after the page has loaded.
// API requests and authenticated business data are deliberately never cached.
if ('serviceWorker' in navigator) {
  window.addEventListener('load', () => {
    navigator.serviceWorker.register('/sw.js', { scope: '/' }).catch((error) => {
      console.warn('TouchIn offline app shell is unavailable:', error);
    });
  });
}
