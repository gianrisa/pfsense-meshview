<?php
/*
 * meshview.inc
 *
 * Registers the meshview widget with the pfSense dashboard.
 * Install: /usr/local/www/widgets/include/meshview.inc
 *
 * Per pfSense 2.8 convention, metadata is exposed via globals named
 * after the widget basename. The dashboard framework reads these to
 * generate the title bar and decide whether to show the wrench icon.
 */

$meshview_title = gettext("LAN Mesh & Devices");

// Optional: where to send the user when they click the title text.
// Pointing at the dashboard itself for now since we don't have a
// dedicated status page yet (phase 2 will likely add one).
$meshview_title_link = "index.php";

// Allow multiple instances of the widget on the same dashboard, e.g. one
// filtered to AVM/FRITZ and one to Sonos. Each instance keeps its own
// settings under config.xml.
$meshview_allow_multiple_widget_copies = false;
