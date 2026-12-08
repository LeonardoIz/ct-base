<?php
session_start();
$_SESSION['visits'] = ($_SESSION['visits'] ?? 0) + 1;
printf("Hello from php-fpm (uid %d), visit %d\n", posix_getuid(), $_SESSION['visits']);
