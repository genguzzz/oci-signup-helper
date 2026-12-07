"""Unit tests for OCI & CyberSource network error code extraction and redaction."""

from __future__ import annotations

from selfhost_helper.net_errors import parse_network_error, should_inspect_response


def test_parse_cybersource_481_from_http_200_html() -> None:
    url = "https://secureacceptance.cybersource.com/silent/pay?token=supersecret"
    html = (
        '<form><input type="hidden" name="decision" value="REVIEW"/>'
        '<input type="hidden" name="reason_code" value="481"/>'
        '<input type="hidden" name="message" value="Decision Manager review for alice@example.com"/></form>'
    )
    assert should_inspect_response(url, 200, "text/html") is True
    err = parse_network_error(url, 200, "text/html", html, stage="stage3_payment")
    assert err is not None
    assert err["code"] == "481"
    assert err["category"] == "payment_risk"
    assert err["http_status"] == 200
    assert "supersecret" not in err["endpoint"]
    assert "alice@example.com" not in err["message"]


def test_parse_oci_csdm000_and_abc_json_errors() -> None:
    url = "https://signup.oraclecloud.com/api/v1/payment/verify"
    csdm = parse_network_error(
        url,
        400,
        "application/json",
        '{"errorCode": "CSDM000", "message": "Card verification rejected by risk engine"}',
        stage="stage3_payment",
    )
    assert csdm is not None
    assert csdm["code"] == "CSDM000"
    assert csdm["category"] == "risk_block"

    abc_url = "https://signup.oraclecloud.com/api/v1/tenants/create"
    abc = parse_network_error(
        abc_url,
        400,
        "application/json",
        '{"code": "ABC", "message": "Transaction cannot be completed"}',
        stage="stage3_submit",
    )
    assert abc is not None
    assert abc["code"] == "ABC"
    assert abc["category"] == "signup_reject"


def test_ignore_static_assets_and_cybersource_accept_100() -> None:
    assert should_inspect_response("https://signup.oraclecloud.com/static/app.js", 200, "application/javascript") is False
    assert should_inspect_response("https://imgs.hcaptcha.com/tile.jpg", 200, "image/jpeg") is False

    ok = parse_network_error(
        "https://secureacceptance.cybersource.com/silent/pay",
        200,
        "application/json",
        '{"decision": "ACCEPT", "reason_code": "100", "message": "Request was processed successfully."}',
        stage="stage3_payment",
    )
    assert ok is None


def test_ignore_benign_states_country_not_supported() -> None:
    benign = parse_network_error(
        "https://signup-api.oraclecloud.com/20200828/states?countryId=SG",
        400,
        "application/json",
        '{"message": "CountryId is not supported.", "code": 400}',
        stage="stage2_account",
    )
    assert benign is None

    # Real server/WAF errors on /states must still be captured
    real_err = parse_network_error(
        "https://signup-api.oraclecloud.com/20200828/states?countryId=SG",
        403,
        "application/json",
        '{"message": "Access denied"}',
        stage="stage2_account",
    )
    assert real_err is not None
    assert real_err["http_status"] == 403


def test_parse_uco_maximum_tries_as_attempt_limit() -> None:
    err = parse_network_error(
        "https://shop.oracle.com/ords/osp/checkout/v1/headers/1/secure-acceptance",
        429,
        "application/json",
        '{"message":"UCO_MAXIMUM_TRIES_ERROR_MSG"}',
    )
    assert err is not None
    assert err["code"] == "UCO_MAXIMUM_TRIES"
    assert err["category"] == "attempt_limit"
