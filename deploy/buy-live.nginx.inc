    location ^~ /go-pay/admin/ { return 302 /admin/; }

    location ^~ /go-pay/ {
        proxy_pass http://127.0.0.1:18085;
    }

    location ^~ /admin/ {
        limit_req zone=wp_auth_rate burst=20 nodelay;
        limit_req_status 429;
        proxy_pass http://127.0.0.1:18086;
    }

    location = /admin { return 308 /admin/; }
    location = /checkout { return 308 /checkout/$is_args$args; }
    location = /orders-success { return 308 /orders-success/$is_args$args; }

    location ~* "^/wp-content/uploads/[0-9]{4}/[0-9]{2}/[^/]+\.(png|jpe?g|webp|gif|avif)$" {
        try_files $uri =404;
        add_header X-Content-Type-Options nosniff always;
        expires 7d;
    }
    location /wp-content/ { return 404; }
    location ^~ /.well-known/ { try_files $uri =404; }
    location ~ \.php(?:/|$) { return 404; }
    location ^~ /wp-admin/ { return 404; }
    location ^~ /wp-json/ { return 404; }
    location = /xmlrpc.php { return 404; }

    location / { proxy_pass http://127.0.0.1:18086; }

    client_max_body_size 3m;
    access_log off;
    proxy_http_version 1.1;
    proxy_set_header Connection "";
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_connect_timeout 2s;
    proxy_read_timeout 25s;
