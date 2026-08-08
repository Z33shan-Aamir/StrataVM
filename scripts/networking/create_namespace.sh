#!/bin/bash

TENANT="$1"
sudo ip netns create "$TENANT"