-- the landing files' payments per day - read on the node in the ETL user's own context (the platform's view
-- taxi.landing_payments: acl_user_call with the user's S3 secret), kept beside the intermediate table (var stage)
{{ config(materialized='table', database='taxi', schema=var('stage'), alias='landing_daily_' ~ var('runner')) }}
select paid_on, nature, count(*) as payments, sum(amount) as amount
from taxi.landing_payments
group by all
