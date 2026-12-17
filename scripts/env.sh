# Load KEY=VALUE pairs from a .env file without executing shell syntax.
# Usage: . scripts/env.sh; load_env .env
load_env() {
  env_file="${1:-.env}"
  [ -f "$env_file" ] || return 0
  while true; do
    line=""
    if IFS= read -r line; then
      :
    else
      [ -n "$line" ] || break
    fi
    case "$line" in
      ""|\#*) continue ;;
    esac
    key=${line%%=*}
    if [ "$key" = "$line" ]; then
      continue
    fi
    case "$key" in
      ""|[0-9]*|*[!A-Za-z0-9_]*) continue ;;
    esac
    value=${line#*=}
    case "$value" in
      \"*\") value=${value#\"}; value=${value%\"} ;;
      \'*\') value=${value#\'}; value=${value%\'} ;;
    esac
    export "$key=$value"
  done < "$env_file"
}
