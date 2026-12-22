#!/bin/sh
# git asks for a username, then a password; the token never lands in the remote URL or on disk.
case "$1" in Username*) echo x-access-token ;; *) echo "$GITHUB_TOKEN" ;; esac
