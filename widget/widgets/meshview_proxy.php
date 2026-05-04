<?php
/*
 * meshview_proxy.php
 *
 * Tiny proxy so the dashboard widget (rendered in the browser) can talk
 * to the meshview collector without the collector needing to listen on
 * a public port. The proxy runs server-side under pfSense's nginx/PHP,
 * so it inherits pfSense's auth — only logged-in admins can hit it.
 *
 * Configure the collector URL via /usr/local/etc/meshview/widget.conf
 * (one line: COLLECTOR_URL=http://127.0.0.1:8088). Defaults are sane.
 */

require_once("guiconfig.inc");

$default_url = "http://127.0.0.1:8088";
$conf_path   = "/usr/local/etc/meshview/widget.conf";
$collector   = $default_url;

if (file_exists($conf_path)) {
    foreach (file($conf_path, FILE_IGNORE_NEW_LINES | FILE_SKIP_EMPTY_LINES) as $line) {
        if (preg_match('/^\s*COLLECTOR_URL\s*=\s*(\S+)/', $line, $m)) {
            $collector = rtrim($m[1], '/');
        }
    }
}

// Whitelist the path so the proxy can only hit the collector's API,
// not arbitrary URLs. This is important — never trust client input
// to construct backend URLs.
$path = $_GET['path'] ?? '/api/health';
if (!preg_match('#^/api/[a-zA-Z0-9/_.\-]*$#', $path)) {
    http_response_code(400);
    header('Content-Type: application/json');
    echo json_encode(["error" => "bad path"]);
    exit;
}

$ch = curl_init($collector . $path);
curl_setopt_array($ch, [
    CURLOPT_RETURNTRANSFER => true,
    CURLOPT_TIMEOUT        => 5,
    CURLOPT_CONNECTTIMEOUT => 2,
    CURLOPT_HTTPHEADER     => ["Accept: application/json"],
]);
$body = curl_exec($ch);
$code = curl_getinfo($ch, CURLINFO_HTTP_CODE);
$err  = curl_error($ch);
curl_close($ch);

header('Content-Type: application/json; charset=utf-8');
header('Cache-Control: no-store');

if ($body === false || $code === 0) {
    http_response_code(502);
    echo json_encode([
        "error" => "collector unreachable",
        "detail" => $err,
        "url" => $collector . $path,
    ]);
    exit;
}

http_response_code($code);
echo $body;
