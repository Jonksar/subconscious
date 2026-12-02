package subconscious

import _ "embed"

//go:embed dashboard_app.html
var dashboardHTML string

//go:embed dashboard_app.css
var dashboardCSS string

//go:embed dashboard_app.js
var dashboardJS string
