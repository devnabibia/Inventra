# Inventra Android app

Inventra's Android app packages the existing Svelte dashboard with Capacitor. It uses the same Go API, authentication, business tenants, branches and data as the web application.

## Build locally

Requirements: Node.js 22+, Java 21, and Android Studio with the Android SDK installed.

```powershell
cd web
npm install
$env:VITE_API_BASE_URL = "https://inventra-api-ik25.onrender.com"
npm run build
npx cap add android
npx cap sync android
npx cap open android
```

In Android Studio, select the debug build variant and build the APK, or run:

```powershell
cd android
.\gradlew.bat assembleDebug
```

The debug APK is written to `android/app/build/outputs/apk/debug/app-debug.apk`.

## Automated APK

GitHub Actions builds the Android project on pushes to `master` and on manual workflow dispatch. Download the `inventra-android-apk` artifact from the completed **Android APK** workflow run.

The workflow currently produces an installable debug APK for testing. A signed release APK/AAB for Play Store distribution requires a private Android signing key and GitHub Actions secrets; never commit the signing key or passwords.

## API connectivity

The Android build points directly to the production Go API. The API's `CORS_ORIGINS` setting must allow the Capacitor Android WebView origin `https://localhost` for authenticated requests from the installed app.


## Barcode scanning

The Android app includes a camera-based barcode scanner for POS checkout. The first scan may prompt Google Play services to download its barcode-scanning component; wait for the installation notice, then tap **Scan barcode** again.

Scanned values are matched against the product's saved barcode first, then its SKU. Owners and managers can save an EAN, UPC or Code 128 value in the optional Barcode field when creating a product (including the quick-create form inside purchase orders). The manual SKU field remains available on web and mobile if the camera or Google scanner component is unavailable.
